package compiler

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/lexer"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// cleanExponentialFormat removes leading zeros from exponent to match JS format
// e.g., "1e-07" -> "1e-7", "1e+25" -> "1e+25"
func cleanExponentialFormat(s string) string {
	// Find the 'e' or 'E'
	for i := 0; i < len(s); i++ {
		if s[i] == 'e' || s[i] == 'E' {
			// Check if next char is + or -
			if i+1 < len(s) && (s[i+1] == '+' || s[i+1] == '-') {
				sign := s[i+1]
				// Remove leading zeros from exponent
				expStart := i + 2
				j := expStart
				for j < len(s) && s[j] == '0' {
					j++
				}
				// If all zeros or no digits after sign, keep one zero
				if j >= len(s) {
					return s[:i+2] + "0"
				}
				// Reconstruct: mantissa + e + sign + trimmed exponent
				return s[:i+1] + string(sign) + s[j:]
			}
			break
		}
	}
	return s
}

// numberToPropertyKey converts a float to a string following ECMAScript ToString specification
// This matches the behavior in Value.ToString() for consistency
func numberToPropertyKey(f float64) string {
	// If it's an integer, format without decimal
	if f == float64(int64(f)) {
		return strconv.FormatInt(int64(f), 10)
	}

	// ECMAScript ToString specification (7.1.12.1):
	// Use exponential notation for very small or very large numbers
	absF := math.Abs(f)
	// If |f| < 1e-6 or |f| >= 1e21, use exponential notation
	// Otherwise use fixed notation
	if absF != 0 && (absF < 1e-6 || absF >= 1e21) {
		// Use exponential notation and clean up the format
		exp := strconv.FormatFloat(f, 'e', -1, 64)
		return cleanExponentialFormat(exp)
	}
	// Use fixed notation
	return strconv.FormatFloat(f, 'f', -1, 64)
}

// extractPropertyName extracts the property name from a class member key
func (c *Compiler) extractPropertyName(key parser.Expression) string {
	switch k := key.(type) {
	case *parser.Identifier:
		return k.Value
	case *parser.StringLiteral:
		return k.Value
	case *parser.NumberLiteral:
		return numberToPropertyKey(k.Value)
	case *parser.BigIntLiteral:
		// BigInt keys are converted to their string representation (without 'n')
		return k.Value
	case *parser.ComputedPropertyName:
		// Try to extract constant property name first
		if constantName, isConstant := c.tryExtractConstantComputedPropertyName(k.Expr); isConstant {
			return constantName
		}

		// For computed properties, try to evaluate the expression at compile time if possible
		// For now, use a placeholder name
		if ident, ok := k.Expr.(*parser.Identifier); ok {
			return fmt.Sprintf("__computed_%s", ident.Value)
		} else if literal, ok := k.Expr.(*parser.StringLiteral); ok {
			return literal.Value
		} else if literal, ok := k.Expr.(*parser.NumberLiteral); ok {
			return numberToPropertyKey(literal.Value)
		} else if literal, ok := k.Expr.(*parser.BigIntLiteral); ok {
			return literal.Value
		} else {
			return fmt.Sprintf("__computed_%p", k.Expr)
		}
	default:
		return fmt.Sprintf("__unknown_%p", key)
	}
}

// tryExtractConstantComputedPropertyName attempts to extract a constant property name
// from a computed property expression, returning the name and whether it's constant
func (c *Compiler) tryExtractConstantComputedPropertyName(expr parser.Expression) (string, bool) {
	switch e := expr.(type) {
	case *parser.StringLiteral:
		return e.Value, true
	case *parser.NumberLiteral:
		return fmt.Sprintf("%v", e.Value), true
	case *parser.MemberExpression:
		// Check for Symbol.iterator but do not stringize; let runtime carry the singleton symbol
		if obj, ok := e.Object.(*parser.Identifier); ok && obj.Value == "Symbol" {
			if prop, ok := e.Property.(*parser.Identifier); ok && prop.Value == "iterator" {
				return "__COMPUTED_PROPERTY__", true
			}
		}
		return "", false
	default:
		return "", false
	}
}

// preEvaluateComputedFieldKeys evaluates computed property keys at class definition time
// Per ECMAScript, the key expression in `[expr] = value` must be evaluated when the class
// is defined, not when instances are created. This function:
// 1. Iterates through ALL fields (both static and instance) with computed keys in declaration order
// 2. Allocates a register and compiles the key expression into it
// 3. Defines a synthetic variable name that can be captured by closures
// 4. Returns a mapping from property index to synthetic variable name
// Note: Per ECMAScript spec step 28, computed keys are evaluated in declaration order
// for all fields, regardless of whether they are static or instance fields.
func (c *Compiler) preEvaluateComputedFieldKeys(node *parser.ClassDeclaration) errors.PaseratiError {
	c.computedFieldKeyVars = make(map[int]string)

	for i, property := range node.Body.Properties {
		// Check if this is a computed property key
		computedKey, isComputed := property.Key.(*parser.ComputedPropertyName)
		if !isComputed {
			continue
		}

		// Create a synthetic variable name for this computed key
		// Both static and instance fields use the same naming scheme
		varName := fmt.Sprintf("__cfk_%d__", i)

		// Allocate a register for this key
		keyReg := c.regAlloc.Alloc()

		// Compile the key expression
		_, err := c.compileNode(computedKey.Expr, keyReg)
		if err != nil {
			c.regAlloc.Free(keyReg)
			return err
		}

		// Convert to property key (calls ToString/ToPrimitive as needed)
		c.emitOpCode(vm.OpToPropertyKey, property.Token.Line)
		c.emitByte(byte(keyReg))
		c.emitByte(byte(keyReg))

		// Define the synthetic variable in the symbol table
		// For instance fields: captured as an upvalue by the constructor closure
		// For static fields: used directly in setupStaticMembers
		c.currentSymbolTable.Define(varName, keyReg)

		// Track the mapping
		c.computedFieldKeyVars[i] = varName

		debugPrintf("// DEBUG preEvaluateComputedFieldKeys: Pre-evaluated key for property %d (static=%v) -> %s (R%d)\n", i, property.IsStatic, varName, keyReg)
	}

	return nil
}

// declareClassPrivateNames scans a class body and declares all private field names
// that this class defines. This must be called after enterClassBrand and before
// compiling any methods, so that nested classes can distinguish their own private
// fields from the outer class's private fields.
func (c *Compiler) declareClassPrivateNames(node *parser.ClassDeclaration) {
	// Declare private properties (fields)
	for _, property := range node.Body.Properties {
		propName := c.extractPropertyName(property.Key)
		if len(propName) > 0 && propName[0] == '#' {
			fieldName := propName[1:] // Strip #
			c.declarePrivateMember(fieldName, PrivateMemberField)
		}
	}

	// Declare private methods and accessors
	for _, method := range node.Body.Methods {
		if method.Kind != "constructor" {
			methodName := c.extractPropertyName(method.Key)
			if len(methodName) > 0 && methodName[0] == '#' {
				fieldName := methodName[1:] // Strip #
				// Determine the kind based on method.Kind
				var kind PrivateMemberKind
				switch method.Kind {
				case "getter":
					kind = PrivateMemberGetter
				case "setter":
					kind = PrivateMemberSetter
				default:
					kind = PrivateMemberMethod
				}
				c.declarePrivateMember(fieldName, kind)
			}
		}
	}
}

// compileClassDeclaration compiles a class declaration into a constructor function + prototype setup
// This follows the approach of desugaring classes to constructor functions + prototypes
func (c *Compiler) compileClassDeclaration(node *parser.ClassDeclaration, hint Register) (Register, errors.PaseratiError) {
	if node.Declare {
		return hint, nil // ambient class: type-only, no runtime code
	}
	debugPrintf("// DEBUG compileClassDeclaration: Starting compilation for class '%s'\n", node.Name.Value)

	// 1. Pre-define the class name in the OUTER scope so the constructor can reference it
	// This is needed for cases like: constructor() { Counter.increment(); }
	// For eval code (isIndirectEval=true), class declarations should be local
	// to the eval's lexical environment, not global.
	// Only a class at the top level of a Script/Module is a global binding;
	// one in a block or a switch's case block is block-scoped.
	isGlobalClassScope := c.enclosing == nil && !c.isIndirectEval && c.currentSymbolTable.Outer == nil
	var classGlobalIdx uint16 // only meaningful when isGlobalClassScope
	var classSpillSlot uint16 // only meaningful when !isGlobalClassScope
	if isGlobalClassScope {
		// Top-level class declaration. The symbol table always binds the
		// plain name (so intra-module references, including recursive
		// self-reference and re-derivation by exports, resolve normally);
		// only the underlying heap slot's key may be namespaced.
		classGlobalIdx = c.GetOrAssignGlobalIndex(c.moduleGlobalKey(node.Name.Value))
		c.currentSymbolTable.DefineGlobal(node.Name.Value, classGlobalIdx)
		debugPrintf("// DEBUG compileClassDeclaration: Pre-defined global class '%s' at index %d\n", node.Name.Value, classGlobalIdx)
	} else {
		// Local class declaration (or eval-scoped class).
		// Pre-allocate a stable spill slot for the binding right now, before the
		// constructor/methods compile, so any closure compiled while the class body
		// compiles (the constructor's own self-reference, other methods, or nested
		// functions inside them) captures the real, final storage location via
		// CaptureFromSpill. The old approach defined this with a nilRegister
		// placeholder that wasn't updated to the real register until after the
		// whole class body - including all its methods - had already compiled, so
		// any closure captured as an upvalue baked in a dangling nilRegister that
		// never got fixed up (#128, same root-cause shape as #117/#119 but for
		// function-scoped classes captured by upvalue instead of module-level
		// ones). A spill slot is index-based like the global slot above, so it's
		// stable across the whole compile - mirrors what compileClassExpression
		// already does for named class expressions.
		//
		// A sibling hoisted function declared earlier in the same block may
		// already have forced this class's spill slot into existence (see
		// #141: the block-level pre-registration step that runs before hoisted
		// function bodies compile) so that its own body - compiled ahead of
		// this class's sequential position - could capture the real, final
		// storage location too. Reuse that slot instead of allocating a
		// second one, or the hoisted function's early capture and this
		// declaration's own constructor store would end up in different
		// slots.
		if existing, ok := c.currentSymbolTable.store[node.Name.Value]; ok && existing.IsSpilled {
			classSpillSlot = existing.SpillIndex
			debugPrintf("// DEBUG compileClassDeclaration: Reusing pre-registered spill slot %d for local class '%s'\n", classSpillSlot, node.Name.Value)
		} else {
			classSpillSlot = c.AllocSpillSlot()
			debugPrintf("// DEBUG compileClassDeclaration: Pre-defined local class '%s' in spill slot %d\n", node.Name.Value, classSpillSlot)
		}
		c.currentSymbolTable.DefineSpilled(node.Name.Value, classSpillSlot)
	}

	// Per ECMAScript spec (sec-runtime-semantics-classdefinitionevaluation):
	// Create an inner scope with an immutable binding of the class name.
	// This ensures methods inside the class see the immutable binding.
	// The inner binding shares storage with the outer binding (global index or
	// spill slot). The TDZ case (class x extends x {}) is handled specially in
	// heritage resolution.
	var prevSymbolTable *SymbolTable
	var innerSlot uint16 // the inner binding's own storage
	if node.Name.Value != "" {
		prevSymbolTable = c.currentSymbolTable
		c.currentSymbolTable = NewEnclosedSymbolTable(c.currentSymbolTable)
		// The inner binding is a separate immutable binding: reassigning the
		// outer class name (C = null) must not change what the class's own
		// methods see through C. It gets its own spill slot, initialized
		// with the constructor before static elements are evaluated.
		innerSlot = c.AllocSpillSlot()
		c.currentSymbolTable.DefineSpilledStrictImmutable(node.Name.Value, innerSlot)
		debugPrintf("// DEBUG compileClassDeclaration: Created inner immutable binding for class '%s'\n", node.Name.Value)
	}

	// Resolve super class INSIDE the inner scope so closures in heritage clause
	// capture the inner class name binding (per spec step 6a)
	var superConstructorReg Register = BadRegister
	var needToFreeSuperReg bool
	var cachedProtoReg Register = BadRegister
	var needToFreeCachedProtoReg bool
	if node.SuperClass != nil {
		// Check if extending null (class extends null)
		if _, isNull := node.SuperClass.(*parser.NullLiteral); isNull {
			// Extending null - no superclass constructor to load
			debugPrintf("// DEBUG compileClassDeclaration: Class '%s' extends null\n", node.Name.Value)
			superConstructorReg = BadRegister
			needToFreeSuperReg = false
		} else {
			// Check if it's an Identifier or GenericTypeRef - we can resolve by name
			var superClassName string
			var isNamedRef bool
			if ident, ok := node.SuperClass.(*parser.Identifier); ok {
				superClassName = ident.Value
				isNamedRef = true
			} else if genericTypeRef, ok := node.SuperClass.(*parser.GenericTypeRef); ok {
				superClassName = genericTypeRef.Name.Value
				isNamedRef = true
			}

			if isNamedRef {
				// Check for class x extends x {} - self-reference before class is defined
				// This must throw ReferenceError per ECMAScript spec
				if superClassName == node.Name.Value {
					// Emit code to throw ReferenceError at runtime
					c.emitTDZError(BadRegister, superClassName, node.Token.Line)
					// We still need a register for the code flow, but it will never be used
					superConstructorReg = c.regAlloc.Alloc()
					needToFreeSuperReg = true
				} else {
					// Look up the parent class constructor by name
					symbol, defTable, exists := c.currentSymbolTable.Resolve(superClassName)
					if exists {
						if symbol.IsGlobal {
							superConstructorReg = c.regAlloc.Alloc()
							needToFreeSuperReg = true
							c.emitGetGlobal(superConstructorReg, symbol.GlobalIndex, node.Token.Line)
						} else if symbol.IsNamespaceProperty {
							// A class the enclosing namespace exports lives on the
							// namespace object.
							superConstructorReg = c.regAlloc.Alloc()
							needToFreeSuperReg = true
							base := &parser.Identifier{Token: node.Token, Value: superClassName}
							if _, err := c.compileNode(base, superConstructorReg); err != nil {
								if prevSymbolTable != nil {
									c.currentSymbolTable = prevSymbolTable
								}
								c.regAlloc.Free(superConstructorReg)
								return BadRegister, err
							}
						} else if symbol.IsSpilled {
							// Spilled variable - load from spill slot
							superConstructorReg = c.regAlloc.Alloc()
							needToFreeSuperReg = true
							c.emitLoadSpill(superConstructorReg, symbol.SpillIndex, node.Token.Line)
						} else if !c.isInCurrentScopeChain(defTable) && c.enclosing != nil {
							// Symbol from enclosing function's scope - compile as expression
							// for proper upvalue access through the closure mechanism
							superConstructorReg = c.regAlloc.Alloc()
							needToFreeSuperReg = true
							_, err := c.compileNode(node.SuperClass, superConstructorReg)
							if err != nil {
								if prevSymbolTable != nil {
									c.currentSymbolTable = prevSymbolTable
								}
								c.regAlloc.Free(superConstructorReg)
								return BadRegister, err
							}
						} else {
							superConstructorReg = symbol.Register
							needToFreeSuperReg = false
						}
					} else if c.IsModuleMode() && c.moduleBindings != nil && c.moduleBindings.IsImported(superClassName) {
						// Imported names are tracked in moduleBindings, never in the
						// symbol table (see syncImportsFromTypeChecker), so an import
						// always reaches this branch. Resolve it as an import rather
						// than falling through to the builtin/global guess below: a
						// module-scope class's global slot may not even be plain-keyed
						// (see moduleGlobalKey, #103/#106), so guessing wrong here would
						// silently read an unrelated, never-written slot.
						superConstructorReg = c.regAlloc.Alloc()
						needToFreeSuperReg = true
						c.emitImportResolve(superConstructorReg, superClassName, node.Token.Line)
					} else {
						// Not in symbol table and not an import - might be a built-in
						// class (Object, Array, etc.) or one of this module's own classes
						// declared further down (#192). Emit code to look up the global
						// variable at runtime.
						globalIdx := c.GetOrAssignGlobalIndex(c.unresolvedGlobalKey(superClassName))
						superConstructorReg = c.regAlloc.Alloc()
						needToFreeSuperReg = true
						c.emitGetGlobal(superConstructorReg, globalIdx, node.Token.Line)
					}
				}
			} else {
				// For arbitrary expressions (like literals, member expressions, etc.),
				// compile the expression to get the value at runtime
				superConstructorReg = c.regAlloc.Alloc()
				needToFreeSuperReg = true
				_, err := c.compileNode(node.SuperClass, superConstructorReg)
				if err != nil {
					if prevSymbolTable != nil {
						c.currentSymbolTable = prevSymbolTable
					}
					c.regAlloc.Free(superConstructorReg)
					return BadRegister, err
				}
			}

			// Emit runtime validation that the superclass is a valid constructor
			// Per ECMAScript: must be callable with [[Construct]], or null
			// The VM will throw TypeError if invalid
			// OpValidateSuperclass also caches the prototype value to avoid duplicate access
			cachedProtoReg = c.regAlloc.Alloc()
			needToFreeCachedProtoReg = true
			c.emitOpCode(vm.OpValidateSuperclass, node.Token.Line)
			c.emitByte(byte(superConstructorReg))
			c.emitByte(byte(cachedProtoReg))
		}
	}

	// 1.5. Enter class brand context for private field tracking
	// Each class gets a unique brand ID to distinguish its private fields from other classes
	brandID := c.enterClassBrand()
	defer c.exitClassBrand()
	// This evaluation of the class declares its own private names.
	c.emitPushPrivateEnv(brandID, node.Token.Line)
	defer c.emitOpCode(vm.OpPopPrivateEnv, node.Token.Line)

	// 1.6. Declare all private fields this class has
	// This must happen BEFORE compiling any methods so nested classes can distinguish
	// their own private fields from the outer class's private fields
	c.declareClassPrivateNames(node)

	// 1.7. Pre-evaluate computed field keys at class definition time
	// Per ECMAScript, computed property keys ([expr]) must be evaluated when the class
	// is defined, not when instances are created
	if err := c.preEvaluateComputedFieldKeys(node); err != nil {
		if prevSymbolTable != nil {
			c.currentSymbolTable = prevSymbolTable
		}
		if needToFreeSuperReg {
			c.regAlloc.Free(superConstructorReg)
		}
		return BadRegister, err
	}

	// 1.8. Pre-evaluate decorator expressions at class definition time
	// Per TC39 spec, decorator expressions are evaluated in source order
	var classDecorators []*decoratorInfo
	if hasDecorators(node) {
		var decErr errors.PaseratiError
		classDecorators, decErr = c.preEvaluateDecorators(node)
		if decErr != nil {
			if prevSymbolTable != nil {
				c.currentSymbolTable = prevSymbolTable
			}
			if needToFreeSuperReg {
				c.regAlloc.Free(superConstructorReg)
			}
			return BadRegister, decErr
		}
		defer c.freeDecoratorRegs(classDecorators)
	}

	// Store decorators for use by setupClassPrototype
	c.currentClassDecorators = classDecorators

	// Initializers added by non-static method decorators run for each new
	// instance, before its fields (#617). Collect them in a hidden binding in
	// the class scope that the constructor's field initialization reads.
	prevInstanceInits := c.currentInstanceInitializers
	c.currentInstanceInitializers = ""
	defer func() { c.currentInstanceInitializers = prevInstanceInits }()
	if classDecorators != nil && hasInstanceMethodDecorators(node) {
		name := "%instanceInitializers"
		slot := c.AllocSpillSlot()
		arrReg := c.regAlloc.Alloc()
		c.emitMakeEmptyArray(arrReg, node.Token.Line)
		c.emitStoreSpill(slot, arrReg, node.Token.Line)
		c.regAlloc.Free(arrReg)
		c.currentSymbolTable.DefineSpilled(name, slot)
		c.currentInstanceInitializers = name
	}

	// 2. Create constructor function
	constructorReg, err := c.compileConstructor(node, superConstructorReg)
	if err != nil {
		if prevSymbolTable != nil {
			c.currentSymbolTable = prevSymbolTable
		}
		if needToFreeSuperReg {
			c.regAlloc.Free(superConstructorReg)
		}
		return BadRegister, err
	}

	// NOTE: No need to update the inner class name binding - it shares storage with the
	// outer binding, which is updated later (after restoring the outer scope).

	// 2.5. For derived classes, set the constructor's internal [[Prototype]] to the parent class
	// This enables static method inheritance: super.staticMethod() in static methods
	if superConstructorReg != BadRegister {
		c.emitOpCode(vm.OpSetClosureProto, node.Token.Line)
		c.emitByte(byte(constructorReg))
		c.emitByte(byte(superConstructorReg))
		debugPrintf("// DEBUG compileClassDeclaration: Set constructor's [[Prototype]] to parent class\n")
	}

	// 3. Set up prototype object with methods
	err = c.setupClassPrototype(node, constructorReg, superConstructorReg, cachedProtoReg)
	if err != nil {
		if prevSymbolTable != nil {
			c.currentSymbolTable = prevSymbolTable
		}
		return BadRegister, err
	}

	if needToFreeSuperReg {
		c.regAlloc.Free(superConstructorReg)
	}
	if needToFreeCachedProtoReg {
		c.regAlloc.Free(cachedProtoReg)
	}

	// Static fields and blocks see the class through its name (the inner
	// binding is initialized before static elements are evaluated), so
	// store the constructor now; step 5 stores it again in case a class
	// decorator replaced it (#608).
	if node.Name.Value != "" {
		c.emitStoreSpill(innerSlot, constructorReg, node.Token.Line)
		if isGlobalClassScope {
			c.emitSetGlobalInit(classGlobalIdx, constructorReg, node.Token.Line)
		} else {
			c.emitStoreSpill(classSpillSlot, constructorReg, node.Token.Line)
		}
	}

	// 4. Set up static members on the constructor
	prevStaticThis, prevInStatic := c.currentStaticInitializerThis, c.inStaticMemberSetup
	c.currentStaticInitializerThis, c.inStaticMemberSetup = constructorReg, true
	err = c.setupStaticMembers(node, constructorReg)
	c.currentStaticInitializerThis, c.inStaticMemberSetup = prevStaticThis, prevInStatic
	if err != nil {
		if prevSymbolTable != nil {
			c.currentSymbolTable = prevSymbolTable
		}
		return BadRegister, err
	}

	// 4.5. Apply class-level decorators (after all members are set up)
	if classDecorators != nil {
		if err := c.applyClassDecorators(node, constructorReg, classDecorators); err != nil {
			if prevSymbolTable != nil {
				c.currentSymbolTable = prevSymbolTable
			}
			return BadRegister, err
		}
	}
	c.currentClassDecorators = nil

	// 5. Store the finished constructor into the class bindings (a class
	// decorator may have replaced it).
	if node.Name.Value != "" && classDecorators != nil {
		c.emitStoreSpill(innerSlot, constructorReg, node.Token.Line)
	}
	// 5. Store the finished constructor into the class binding.
	// For local classes, the inner and outer bindings already share the same
	// spill slot (defined up front in step 1), so a single store satisfies both.
	if isGlobalClassScope {
		// Top-level class declaration - set the global value
		c.emitSetGlobalInit(classGlobalIdx, constructorReg, node.Token.Line)
		debugPrintf("// DEBUG compileClassDeclaration: Set global class '%s' to R%d\n", node.Name.Value, constructorReg)
	} else {
		c.emitStoreSpill(classSpillSlot, constructorReg, node.Token.Line)
		debugPrintf("// DEBUG compileClassDeclaration: Stored local class '%s' constructor into spill slot %d\n", node.Name.Value, classSpillSlot)
		// #132: a class declared directly in a loop body needs the same
		// per-iteration treatment as a let/const there - each iteration's
		// closures over the class name should see that iteration's class,
		// not whichever one the loop ends on.
		c.declareLoopBodyLocalSpill(classSpillSlot)
	}
	if node.Name.Value != "" {
		// Likewise each iteration's class keeps its own inner binding.
		c.declareLoopBodyLocalSpill(innerSlot)
	}
	// constructorReg's value now lives in the global slot or spill slot above
	// (the class's own binding was already predefined as global/spilled back
	// in step 1, so every reference to this class name resolves there, never
	// through this register again) - free it instead of leaking it for the
	// rest of the enclosing function/module's compilation. This is the same
	// missing-free bug already found and fixed for let/const/var
	// declarations: a source file with many sequential top-level class
	// declarations (a common bundler/codegen output shape - e.g.
	// @aws-sdk/client-s3's dist-cjs/index.js declares ~150 `class XCommand
	// extends ... {}` API command classes back to back inside its CJS
	// wrapper function) would otherwise exhaust the 255-register budget at
	// exactly 1 register held per class declaration, regardless of whether
	// it has a superclass. See paserati#426.
	c.regAlloc.Free(constructorReg)

	// Restore outer scope
	if prevSymbolTable != nil {
		c.currentSymbolTable = prevSymbolTable
	}

	// Class declarations don't produce a value for the hint register
	return BadRegister, nil
}

// compileConstructor creates a constructor function from the class constructor method
func (c *Compiler) compileConstructor(node *parser.ClassDeclaration, superConstructorReg Register) (Register, errors.PaseratiError) {
	// Find the constructor method in the class body
	var constructorMethod *parser.MethodDefinition
	for _, method := range node.Body.Methods {
		if method.Kind == "constructor" {
			constructorMethod = method
			break
		}
	}

	// Create function literal for the constructor
	var functionLiteral *parser.FunctionLiteral
	if constructorMethod != nil {
		// Use the existing constructor implementation
		functionLiteral = constructorMethod.Value
	} else {
		// Create default constructor
		functionLiteral = c.createDefaultConstructor(node)
	}

	// Inject field initializers into the constructor body. For a derived
	// class, pendingFieldInits comes back non-nil instead: it must run at
	// each super() call site rather than at a fixed position in the body
	// (see injectFieldInitializers).
	var pendingFieldInits []parser.Statement
	functionLiteral, pendingFieldInits = c.injectFieldInitializers(node, functionLiteral)

	// Store the super class name in the compiler context so compileSuperConstructorCall can use it
	// This is a simple approach that avoids complex free variable handling
	oldSuperClassName := c.compilingSuperClassName
	if node.SuperClass != nil {
		if ident, ok := node.SuperClass.(*parser.Identifier); ok {
			c.compilingSuperClassName = ident.Value
		} else if genericTypeRef, ok := node.SuperClass.(*parser.GenericTypeRef); ok {
			c.compilingSuperClassName = genericTypeRef.Name.Value
		} else {
			c.compilingSuperClassName = node.SuperClass.String()
		}
	}
	defer func() {
		c.compilingSuperClassName = oldSuperClassName
	}()

	oldPendingFieldInits := c.pendingFieldInitStatements
	c.pendingFieldInitStatements = pendingFieldInits
	defer func() {
		c.pendingFieldInitStatements = oldPendingFieldInits
	}()

	// Compile the constructor function
	// Use the class name as the function name for proper function.name property
	// Constructors are always strict mode per ECMAScript spec (class bodies are strict)
	// For anonymous class expressions (names starting with __AnonymousClass_), use empty string
	// For inferred names (from assignment targets), strip the __Inferred__ prefix
	nameHint := node.Name.Value
	if strings.HasPrefix(nameHint, "__AnonymousClass_") {
		nameHint = "" // Anonymous classes have empty name (per ECMAScript spec)
	} else if strings.HasPrefix(nameHint, "__Inferred__") {
		nameHint = strings.TrimPrefix(nameHint, "__Inferred__") // Use the actual inferred name
	}
	funcConstIndex, freeSymbols, err := c.compileFunctionLiteralStrict(functionLiteral, nameHint)
	if err != nil {
		return BadRegister, err
	}

	// Mark the constructor with class-specific flags
	funcConst := c.chunk.Constants[funcConstIndex]
	if funcConst.IsFunction() {
		funcObj := vm.AsFunction(funcConst)
		// All class constructors must be called with 'new', per ECMAScript spec
		funcObj.IsClassConstructor = true
		// A class's toString is the whole class, not its constructor method.
		funcObj.SourceText = c.sourceTextOf(node)
		// Mark as derived constructor if this class extends another class
		if node.SuperClass != nil {
			funcObj.IsDerivedConstructor = true
		}
	}

	// Create closure for constructor
	constructorReg := c.regAlloc.Alloc()
	c.emitClosure(constructorReg, funcConstIndex, functionLiteral, freeSymbols)

	debugPrintf("// DEBUG compileConstructor: Constructor compiled to R%d\n", constructorReg)
	return constructorReg, nil
}

// createDefaultConstructor creates a default constructor function when none is provided
func (c *Compiler) createDefaultConstructor(node *parser.ClassDeclaration) *parser.FunctionLiteral {
	// Create parameter list and body
	var parameters []*parser.Parameter
	var restParameter *parser.RestParameter
	var statements []parser.Statement

	if node.SuperClass != nil {
		// Derived class: default constructor is constructor(...args) { super(...args); }
		// Per ECMAScript spec, derived classes must forward all arguments to super
		argsIdent := &parser.Identifier{
			Token: node.Token,
			Value: "args",
		}
		restParameter = &parser.RestParameter{
			Token: node.Token,
			Name:  argsIdent,
		}

		// Create super(...args) call with spread
		superCall := &parser.ExpressionStatement{
			Token: node.Token,
			Expression: &parser.CallExpression{
				Token:    node.Token,
				Function: &parser.SuperExpression{Token: node.Token},
				Arguments: []parser.Expression{
					&parser.SpreadElement{
						Token:    node.Token,
						Argument: argsIdent,
					},
				},
			},
		}
		statements = []parser.Statement{superCall}
	} else {
		// Base class: empty constructor with no parameters
		parameters = []*parser.Parameter{}
		statements = []parser.Statement{}
	}

	body := &parser.BlockStatement{
		Token:      node.Token,
		Statements: statements,
	}

	// Create function literal
	return &parser.FunctionLiteral{
		Token:         node.Token,
		Name:          nil, // Anonymous constructor
		Parameters:    parameters,
		RestParameter: restParameter,
		Body:          body,
	}
}

// setupClassPrototype sets up the prototype object with class methods
// superConstructorReg is the register holding the evaluated superclass constructor (BadRegister if none)
func (c *Compiler) setupClassPrototype(node *parser.ClassDeclaration, constructorReg Register, superConstructorReg Register, cachedSuperProtoReg Register) errors.PaseratiError {
	debugPrintf("// DEBUG setupClassPrototype: Setting up prototype for class '%s'\n", node.Name.Value)

	// Create prototype object - if inheriting, use parent instance, otherwise empty object
	prototypeReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(prototypeReg)

	if node.SuperClass != nil {
		// Check if superclass is null (class extends null)
		if _, isNull := node.SuperClass.(*parser.NullLiteral); isNull {
			// Extending null: create empty object, then set its [[Prototype]] to null
			// This allows methods to be added to the object, but the prototype chain ends at null
			debugPrintf("// DEBUG setupClassPrototype: Class '%s' extends null, creating object with null prototype\n", node.Name.Value)
			c.emitMakeEmptyObject(prototypeReg, node.Token.Line)

			// Use Object.setPrototypeOf(prototypeObj, null) to set the prototype to null
			// Load Object.setPrototypeOf
			objectGlobalIdx := c.GetOrAssignGlobalIndex("Object")
			objectReg := c.regAlloc.Alloc()
			defer c.regAlloc.Free(objectReg)
			c.emitGetGlobal(objectReg, objectGlobalIdx, node.Token.Line)

			setProtoNameIdx := c.chunk.AddConstant(vm.String("setPrototypeOf"))
			setProtoReg := c.regAlloc.Alloc()
			defer c.regAlloc.Free(setProtoReg)
			c.emitGetProp(setProtoReg, objectReg, setProtoNameIdx, node.Token.Line)

			// Call Object.setPrototypeOf(prototypeReg, null)
			nullConstIdx := c.chunk.AddConstant(vm.Null)
			nullReg := c.regAlloc.Alloc()
			defer c.regAlloc.Free(nullReg)
			c.emitLoadConstant(nullReg, nullConstIdx, node.Token.Line)

			callRegs := c.regAlloc.AllocContiguous(3) // [function, arg1, arg2]
			defer func() {
				for i := 0; i < 3; i++ {
					c.regAlloc.Free(callRegs + Register(i))
				}
			}()
			c.emitMove(callRegs, setProtoReg, node.Token.Line)
			c.emitMove(callRegs+1, prototypeReg, node.Token.Line)
			c.emitMove(callRegs+2, nullReg, node.Token.Line)

			resultReg := c.regAlloc.Alloc()
			defer c.regAlloc.Free(resultReg)
			c.emitCall(resultReg, callRegs, 2, node.Token.Line)
		} else if cachedSuperProtoReg != BadRegister {
			// Use the cached prototype from OpValidateSuperclass to avoid duplicate .prototype access
			// Call Object.create(cachedSuperProtoReg) to create the derived prototype
			debugPrintf("// DEBUG setupClassPrototype: Using cached prototype from OpValidateSuperclass\n")
			c.createInheritedPrototypeFromCachedProto(cachedSuperProtoReg, prototypeReg, node.Token.Line)
		} else {
			// Fallback path (shouldn't normally happen for non-null superclasses)
			// Get the superclass name for compilation
			var superClassName string
			var isNamedRef bool
			if ident, ok := node.SuperClass.(*parser.Identifier); ok {
				superClassName = ident.Value
				isNamedRef = true
			} else if genericTypeRef, ok := node.SuperClass.(*parser.GenericTypeRef); ok {
				// For generic type references like Container<T>, extract just the base name
				superClassName = genericTypeRef.Name.Value
				isNamedRef = true
				if debugCompiler {
					debugPrintf("// DEBUG setupClassPrototype: Extracted base class name '%s' from generic type '%s'\n", superClassName, genericTypeRef.String())
				}
			}

			if isNamedRef {
				debugPrintf("// DEBUG setupClassPrototype: Class '%s' extends '%s', calling createInheritedPrototype\n", node.Name.Value, superClassName)
				// Create prototype as an instance of the parent class
				err := c.createInheritedPrototype(superClassName, prototypeReg)
				if err != nil {
					debugPrintf("// DEBUG setupClassPrototype: Warning - could not set up inheritance from '%s': %v\n", superClassName, err)
					// Fall back to empty object
					c.emitMakeEmptyObject(prototypeReg, node.Token.Line)
				}
			} else if superConstructorReg != BadRegister {
				// For complex expressions (e.g., (calls++, C)), use the already-compiled
				// superclass constructor register to create Object.create(super.prototype)
				err := c.createInheritedPrototypeFromReg(superConstructorReg, prototypeReg, node.Token.Line)
				if err != nil {
					c.emitMakeEmptyObject(prototypeReg, node.Token.Line)
				}
			} else {
				// No superclass register available - fall back to empty object
				c.emitMakeEmptyObject(prototypeReg, node.Token.Line)
			}
		}
	} else {
		debugPrintf("// DEBUG setupClassPrototype: Class '%s' has no superclass, creating empty prototype\n", node.Name.Value)
		// No inheritance - create empty prototype
		c.emitMakeEmptyObject(prototypeReg, node.Token.Line)
	}

	// Set constructor.prototype = prototypeObject
	prototypeNameIdx := c.chunk.AddConstant(vm.String("prototype"))
	c.emitSetProp(constructorReg, prototypeReg, prototypeNameIdx, node.Token.Line)

	// Check for computed method with key "constructor" - per ECMAScript,
	// computed property names take precedence and prototype.constructor should not be auto-set
	hasComputedConstructor := false
	for _, method := range node.Body.Methods {
		if method.Kind != "constructor" && !method.IsStatic {
			if computedKey, isComputed := method.Key.(*parser.ComputedPropertyName); isComputed {
				// Check if the computed key is a string literal "constructor"
				if strLit, ok := computedKey.Expr.(*parser.StringLiteral); ok && strLit.Value == "constructor" {
					hasComputedConstructor = true
					break
				}
			}
		}
	}

	// Set prototypeObject.constructor = constructor (non-enumerable per ECMAScript)
	// This is crucial for inheritance - it fixes the constructor reference
	// Do this BEFORE adding other methods to maintain proper property insertion order
	// Skip this if prototype is null (class extends null) or if there's a computed "constructor" method
	if _, isNull := node.SuperClass.(*parser.NullLiteral); !isNull && !hasComputedConstructor {
		constructorNameIdx := c.chunk.AddConstant(vm.String("constructor"))
		// Use OpDefineMethod to make constructor non-enumerable (writable, configurable, not enumerable)
		c.emitDefineMethod(prototypeReg, constructorReg, constructorNameIdx, node.Token.Line)
	}

	// Add methods to prototype (excluding constructor, static methods, and private methods)
	for _, method := range node.Body.Methods {
		if method.Kind != "constructor" && !method.IsStatic {
			// Skip private methods - they're handled as field initializers
			methodName := c.extractPropertyName(method.Key)
			if len(methodName) > 0 && methodName[0] == '#' {
				debugPrintf("// DEBUG setupClassPrototype: Skipping private method '%s' (handled as field initializer)\n", methodName)
				continue
			}

			if method.Kind == "getter" {
				err := c.addGetterToPrototype(method, prototypeReg, node.Name.Value)
				if err != nil {
					return err
				}
			} else if method.Kind == "setter" {
				err := c.addSetterToPrototype(method, prototypeReg, node.Name.Value)
				if err != nil {
					return err
				}
			} else {
				err := c.addMethodToPrototype(method, prototypeReg, node.Name.Value)
				if err != nil {
					return err
				}
			}
		}
	}

	debugPrintf("// DEBUG setupClassPrototype: Prototype setup complete for class '%s'\n", node.Name.Value)
	return nil
}

// addMethodToPrototype compiles a method and adds it to the prototype object
func (c *Compiler) addMethodToPrototype(method *parser.MethodDefinition, prototypeReg Register, className string) errors.PaseratiError {
	debugPrintf("// DEBUG addMethodToPrototype: Adding method '%s' to prototype\n", c.extractPropertyName(method.Key))

	// Compile the method function with class context
	nameHint := c.extractPropertyName(method.Key)
	funcConstIndex, freeSymbols, err := c.compileFunctionLiteralWithThisClass(method.Value, nameHint, className)
	if err != nil {
		return err
	}

	// Create closure for method
	methodReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(methodReg)
	c.emitClosure(methodReg, funcConstIndex, method.Value, freeSymbols)

	// Apply method decorators (if any) before installing on prototype
	if len(method.Decorators) > 0 && c.currentClassDecorators != nil {
		decs := c.getMethodDecorators(method, c.currentClassDecorators)
		if err := c.applyMethodDecorators(decs, methodReg, method); err != nil {
			return err
		}
	}

	// Add method to prototype: prototype[methodName] = methodFunction
	if computedKey, isComputed := method.Key.(*parser.ComputedPropertyName); isComputed {
		// For computed properties, use OpDefineMethodComputed to set [[HomeObject]]
		keyReg := c.regAlloc.Alloc()
		defer c.regAlloc.Free(keyReg)
		_, err := c.compileNode(computedKey.Expr, keyReg)
		if err != nil {
			return err
		}
		// Use OpDefineMethodComputed for dynamic property access with [[HomeObject]]
		c.emitOpCode(vm.OpDefineMethodComputed, method.Token.Line)
		c.emitByte(byte(prototypeReg)) // Object register
		c.emitByte(byte(methodReg))    // Value register (method function)
		c.emitByte(byte(keyReg))       // Key register (computed at runtime)
	} else {
		// Use OpDefineMethod to create non-enumerable method
		methodNameIdx := c.chunk.AddConstant(vm.String(c.extractPropertyName(method.Key)))
		c.emitDefineMethod(prototypeReg, methodReg, methodNameIdx, method.Token.Line)
	}

	debugPrintf("// DEBUG addMethodToPrototype: Method '%s' added to prototype\n", c.extractPropertyName(method.Key))
	return nil
}

// addGetterToPrototype compiles a getter and adds it to the prototype object
func (c *Compiler) addGetterToPrototype(method *parser.MethodDefinition, prototypeReg Register, className string) errors.PaseratiError {
	debugPrintf("// DEBUG addGetterToPrototype: Adding getter '%s' to prototype\n", c.extractPropertyName(method.Key))

	// Compile the getter function with class context
	nameHint := "get " + c.extractPropertyName(method.Key)
	funcConstIndex, freeSymbols, err := c.compileFunctionLiteralWithThisClass(method.Value, nameHint, className)
	if err != nil {
		return err
	}

	// Create closure for getter
	getterReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(getterReg)
	c.emitClosure(getterReg, funcConstIndex, method.Value, freeSymbols)

	// Apply getter decorators (if any)
	if len(method.Decorators) > 0 && c.currentClassDecorators != nil {
		decs := c.getMethodDecorators(method, c.currentClassDecorators)
		if err := c.applyMethodDecorators(decs, getterReg, method); err != nil {
			return err
		}
	}

	// Undefined setter
	setterReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(setterReg)
	c.emitLoadUndefined(setterReg, method.Token.Line)

	// Check if property name is computed
	if computedKey, isComputed := method.Key.(*parser.ComputedPropertyName); isComputed {
		// For computed properties, evaluate the key expression at runtime
		keyReg := c.regAlloc.Alloc()
		defer c.regAlloc.Free(keyReg)
		_, err := c.compileNode(computedKey.Expr, keyReg)
		if err != nil {
			return err
		}
		// Use OpDefineAccessorDynamic for runtime-computed property name
		c.emitDefineAccessorDynamic(prototypeReg, getterReg, setterReg, keyReg, false, method.Token.Line)
		debugPrintf("// DEBUG addGetterToPrototype: Getter with computed key defined on prototype\n")
	} else {
		// For literal property names, use constant-based OpDefineAccessor (faster)
		propName := c.extractPropertyName(method.Key)
		nameIdx := c.chunk.AddConstant(vm.String(propName))
		c.emitDefineAccessor(prototypeReg, getterReg, setterReg, nameIdx, false, method.Token.Line)
		debugPrintf("// DEBUG addGetterToPrototype: Getter '%s' defined on prototype\n", propName)
	}

	return nil
}

// addSetterToPrototype compiles a setter and adds it to the prototype object
func (c *Compiler) addSetterToPrototype(method *parser.MethodDefinition, prototypeReg Register, className string) errors.PaseratiError {
	debugPrintf("// DEBUG addSetterToPrototype: Adding setter '%s' to prototype\n", c.extractPropertyName(method.Key))

	// Compile the setter function with class context
	nameHint := "set " + c.extractPropertyName(method.Key)
	funcConstIndex, freeSymbols, err := c.compileFunctionLiteralWithThisClass(method.Value, nameHint, className)
	if err != nil {
		return err
	}

	// Create closure for setter
	setterReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(setterReg)
	c.emitClosure(setterReg, funcConstIndex, method.Value, freeSymbols)

	// Apply setter decorators (if any)
	if len(method.Decorators) > 0 && c.currentClassDecorators != nil {
		decs := c.getMethodDecorators(method, c.currentClassDecorators)
		if err := c.applyMethodDecorators(decs, setterReg, method); err != nil {
			return err
		}
	}

	// Undefined getter
	getterReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(getterReg)
	c.emitLoadUndefined(getterReg, method.Token.Line)

	// Check if property name is computed
	if computedKey, isComputed := method.Key.(*parser.ComputedPropertyName); isComputed {
		// For computed properties, evaluate the key expression at runtime
		keyReg := c.regAlloc.Alloc()
		defer c.regAlloc.Free(keyReg)
		_, err := c.compileNode(computedKey.Expr, keyReg)
		if err != nil {
			return err
		}
		// Use OpDefineAccessorDynamic for runtime-computed property name
		c.emitDefineAccessorDynamic(prototypeReg, getterReg, setterReg, keyReg, false, method.Token.Line)
		debugPrintf("// DEBUG addSetterToPrototype: Setter with computed key defined on prototype\n")
	} else {
		// For literal property names, use constant-based OpDefineAccessor (faster)
		propName := c.extractPropertyName(method.Key)
		nameIdx := c.chunk.AddConstant(vm.String(propName))
		c.emitDefineAccessor(prototypeReg, getterReg, setterReg, nameIdx, false, method.Token.Line)
		debugPrintf("// DEBUG addSetterToPrototype: Setter '%s' defined on prototype\n", propName)
	}

	return nil
}

// flattenCommaExpression returns expr's comma-joined ("," InfixExpression)
// sub-expressions in left-to-right evaluation order. Comma chains parse
// left-associatively (`a,b,c` is `((a,b),c)`), so this recurses down the
// Left spine, collecting terms as it unwinds. Anything that isn't a comma
// InfixExpression is returned as a single-element result unchanged - in
// particular, a "," inside a call's argument list or an object/array
// literal is part of a *different* Expression node entirely (arguments,
// elements, ...), never seen here, so this can't misfire on those.
func flattenCommaExpression(expr parser.Expression) []parser.Expression {
	infix, ok := expr.(*parser.InfixExpression)
	if !ok || infix.Operator != "," {
		return []parser.Expression{expr}
	}
	return append(flattenCommaExpression(infix.Left), infix.Right)
}

// injectFieldInitializers prepares a class's field/private-method/accessor
// initializers for its constructor. For a regular (non-derived) class they
// are spliced directly into the returned function literal's body. For a
// derived class they cannot be safely spliced at a fixed AST position (see
// the comment below), so the returned function literal's body is left
// unchanged and the initializer statements are returned separately, for the
// caller to run at each super() call site instead.
func (c *Compiler) injectFieldInitializers(node *parser.ClassDeclaration, functionLiteral *parser.FunctionLiteral) (*parser.FunctionLiteral, []parser.Statement) {
	// Collect field initializer statements
	var fieldInitializers []parser.Statement

	// Method decorators' instance initializers come first (#617).
	if c.currentInstanceInitializers != "" {
		fieldInitializers = append(fieldInitializers, &parser.RunInitializersStatement{
			Token:        node.Token,
			Initializers: &parser.Identifier{Token: node.Token, Value: c.currentInstanceInitializers},
		})
	}

	// Extract field initializers from class properties
	// Only include instance (non-static) fields - static fields are initialized separately
	fieldsStart := len(fieldInitializers)
	for i, property := range node.Body.Properties {
		// Skip static fields - they're handled by setupStaticMembers, not the constructor
		if property.IsStatic {
			continue
		}
		// A `declare` field (including the ones a JS class gets for its
		// `this.name = value` assignments) is type-only: it defines nothing.
		if property.IsDeclare {
			continue
		}

		// Per ECMAScript: class fields without initializers are initialized to undefined
		initValue := property.Value
		if initValue == nil {
			// Create synthetic undefined literal
			initValue = &parser.UndefinedLiteral{Token: property.Token}
		}

		// Determine the property key to use
		// For computed keys, use the pre-evaluated variable (captured as upvalue)
		// For static keys, use the original key
		var propertyKey parser.Expression
		if varName, hasPreComputed := c.computedFieldKeyVars[i]; hasPreComputed {
			// Use the pre-computed key variable - wrap in ComputedPropertyName to indicate
			// this should be evaluated as an expression (not a static property name)
			propertyKey = &parser.ComputedPropertyName{
				Expr: &parser.Identifier{Token: property.Token, Value: varName},
			}
			debugPrintf("// DEBUG injectFieldInitializers: Using pre-computed key %s for property %d\n", varName, i)
		} else {
			propertyKey = property.Key
		}

		// Create assignment statement: this.propertyName = initializerExpression
		// Mark as field initializer so eval inside can detect this context and forbid 'arguments'
		assignment := &parser.AssignmentExpression{
			Token:    property.Token,
			Operator: "=",
			Left: &parser.MemberExpression{
				Token:    property.Token,
				Object:   &parser.ThisExpression{Token: property.Token},
				Property: propertyKey,
			},
			Value:              initValue,
			IsFieldInitializer: true, // Per ES spec, eval in field initializers forbids 'arguments'
		}

		// Wrap in expression statement
		fieldInitStatement := &parser.ExpressionStatement{
			Token:      property.Token,
			Expression: assignment,
		}

		fieldInitializers = append(fieldInitializers, fieldInitStatement)
		debugPrintf("// DEBUG injectFieldInitializers: Added field initializer for '%s'\n", c.extractPropertyName(property.Key))
	}

	privateStart := len(fieldInitializers)

	// Add private methods as field initializers
	// Private methods are stored via OpSetPrivateMethod (not writable)
	// This allows them to be referenced (e.g., const fn = this.#method) but not reassigned
	// NOTE: The method function is pre-compiled and stored on the constructor in setupStaticMembers.
	// Here we just copy the reference from the constructor to each instance, ensuring all instances
	// share the same function object (per ECMAScript spec).
	// NOTE: Private getters/setters are handled separately below
	for _, method := range node.Body.Methods {
		if method.Kind != "constructor" && !method.IsStatic {
			// Check if this is a private method (key starts with #)
			methodName := c.extractPropertyName(method.Key)
			if len(methodName) > 0 && methodName[0] == '#' {
				// Skip private getters/setters - they need special handling
				if method.Kind == "getter" || method.Kind == "setter" {
					continue
				}

				// Strip the # prefix for the field name argument
				fieldName := methodName[1:]

				// Create a marker call that we'll recognize during compilation
				// this.__copyPrivateMethod__(fieldName)
				// This copies the pre-compiled method from new.target (constructor) to this instance
				callExpr := &parser.CallExpression{
					Token: method.Token,
					Function: &parser.MemberExpression{
						Token:    method.Token,
						Object:   &parser.ThisExpression{Token: method.Token},
						Property: &parser.Identifier{Token: method.Token, Value: "__copyPrivateMethod__"},
					},
					Arguments: []parser.Expression{
						&parser.StringLiteral{Token: method.Token, Value: fieldName},
					},
				}

				fieldInitStatement := &parser.ExpressionStatement{
					Token:      method.Token,
					Expression: callExpr,
				}

				fieldInitializers = append(fieldInitializers, fieldInitStatement)
				debugPrintf("// DEBUG injectFieldInitializers: Added private method copy for '%s'\n", methodName)
			}
		}
	}

	// Handle private getters/setters separately
	// These need to be stored in the privateGetters/privateSetters maps
	// We group them by property name and emit SetPrivateAccessor calls
	type accessorInfo struct {
		getter *parser.FunctionLiteral
		setter *parser.FunctionLiteral
		token  *lexer.Token
	}
	privateAccessors := make(map[string]accessorInfo)

	for _, method := range node.Body.Methods {
		if method.Kind != "constructor" && !method.IsStatic {
			methodName := c.extractPropertyName(method.Key)
			if len(methodName) > 0 && methodName[0] == '#' {
				if method.Kind == "getter" || method.Kind == "setter" {
					// Strip the # prefix for the map key
					fieldName := methodName[1:]
					accessor := privateAccessors[fieldName]
					accessor.token = method.Token
					if method.Kind == "getter" {
						accessor.getter = method.Value
					} else {
						accessor.setter = method.Value
					}
					privateAccessors[fieldName] = accessor
					debugPrintf("// DEBUG injectFieldInitializers: Found private %s for '%s'\n", method.Kind, methodName)
				}
			}
		}
	}

	// Now emit the accessor setup code
	// We need to call: obj.SetPrivateAccessor(name, getter, setter)
	// Since we're in bytecode, we'll emit this as a special private accessor initialization
	accessorNames := make([]string, 0, len(privateAccessors))
	for fieldName := range privateAccessors {
		accessorNames = append(accessorNames, fieldName)
	}
	sort.Strings(accessorNames)
	for _, fieldName := range accessorNames {
		accessor := privateAccessors[fieldName]
		// For now, store these as special field initializers that will be handled
		// during compilation. We'll create a synthetic call to SetPrivateAccessor.
		// This is a bit of a hack, but it works within the current architecture.

		// Create a call expression that represents: this.__setPrivateAccessor__(name, getter, setter)
		// We'll handle this specially in the compiler

		var getterExpr parser.Expression = &parser.Identifier{Token: accessor.token, Value: "undefined"}
		if accessor.getter != nil {
			getterExpr = accessor.getter
		}

		var setterExpr parser.Expression = &parser.Identifier{Token: accessor.token, Value: "undefined"}
		if accessor.setter != nil {
			setterExpr = accessor.setter
		}

		// Create a marker call that we'll recognize during compilation
		callExpr := &parser.CallExpression{
			Token: accessor.token,
			Function: &parser.MemberExpression{
				Token:    accessor.token,
				Object:   &parser.ThisExpression{Token: accessor.token},
				Property: &parser.Identifier{Token: accessor.token, Value: "__setPrivateAccessor__"},
			},
			Arguments: []parser.Expression{
				&parser.StringLiteral{Token: accessor.token, Value: fieldName},
				getterExpr,
				setterExpr,
			},
		}

		fieldInitStatement := &parser.ExpressionStatement{
			Token:      accessor.token,
			Expression: callExpr,
		}

		fieldInitializers = append(fieldInitializers, fieldInitStatement)
		debugPrintf("// DEBUG injectFieldInitializers: Added private accessor initializer for '%s'\n", fieldName)
	}

	// InitializeInstanceElements adds every private method and accessor
	// before running any field initializer, so initializers can use them.
	reordered := make([]parser.Statement, 0, len(fieldInitializers))
	reordered = append(reordered, fieldInitializers[:fieldsStart]...)
	reordered = append(reordered, fieldInitializers[privateStart:]...)
	reordered = append(reordered, fieldInitializers[fieldsStart:privateStart]...)
	fieldInitializers = reordered

	// ADDED: Extract parameter property assignments from constructor parameters
	if functionLiteral.Parameters != nil {
		for _, param := range functionLiteral.Parameters {
			// Check if this parameter has property modifiers
			if param.IsPublic || param.IsPrivate || param.IsProtected || param.IsReadonly {
				// Create assignment statement: this.paramName = paramName
				assignment := &parser.AssignmentExpression{
					Token:    param.Token,
					Operator: "=",
					Left: &parser.MemberExpression{
						Token:    param.Token,
						Object:   &parser.ThisExpression{Token: param.Token},
						Property: param.Name, // Use parameter name as property name
					},
					Value: param.Name, // Assign parameter value to property
				}

				// Wrap in expression statement
				paramPropStatement := &parser.ExpressionStatement{
					Token:      param.Token,
					Expression: assignment,
				}

				fieldInitializers = append(fieldInitializers, paramPropStatement)
				debugPrintf("// DEBUG injectFieldInitializers: Added parameter property assignment for '%s'\n", param.Name.Value)
			}
		}
	}

	// If no field initializers, return original function literal
	if len(fieldInitializers) == 0 {
		return functionLiteral, nil
	}

	isDerivedClass := node.SuperClass != nil
	if isDerivedClass {
		// For a derived class, field initializers must run immediately after
		// `this` is bound by super() - which the spec ties to evaluating the
		// SuperCall itself, not to whatever statement happens to contain it.
		// Trying to find and splice them into the AST next to a super() call
		// only worked when super() was its own top-level statement or comma
		// chain (paserati#180: minifiers commonly merge `super(...);` with
		// the statement after it into `super(...), <next>;`) - it silently
		// missed a super() call nested any deeper, e.g. folded into an `if`
		// condition's comma expression (paserati#504, a real shape produced
		// by minifiers: `if (super(), this.x = t, cond) { ... }`).
		//
		// So leave the constructor body untouched here and instead hand the
		// field initializers back to compileConstructor, which compiles them
		// inline at every super()/super(...) call site
		// (compileSuperConstructorCall / compileSpreadSuperCall), wherever
		// in the body that site actually is.
		debugPrintf("// DEBUG injectFieldInitializers: Deferring %d field initializers to super() call site(s)\n", len(fieldInitializers))
		return functionLiteral, fieldInitializers
	}

	// Regular (non-derived) class - prepend field initializers, there's no
	// super() call to tie them to.
	newStatements := make([]parser.Statement, 0, len(fieldInitializers)+len(functionLiteral.Body.Statements))
	newStatements = append(newStatements, fieldInitializers...)
	newStatements = append(newStatements, functionLiteral.Body.Statements...)

	// Create new function literal with modified body
	newFunctionLiteral := &parser.FunctionLiteral{
		Token:                functionLiteral.Token,
		Name:                 functionLiteral.Name,
		TypeParameters:       functionLiteral.TypeParameters,
		Parameters:           functionLiteral.Parameters,
		RestParameter:        functionLiteral.RestParameter,
		ReturnTypeAnnotation: functionLiteral.ReturnTypeAnnotation,
		Body: &parser.BlockStatement{
			Token:      functionLiteral.Body.Token,
			Statements: newStatements,
		},
	}

	debugPrintf("// DEBUG injectFieldInitializers: Created constructor with %d field initializers\n", len(fieldInitializers))
	return newFunctionLiteral, nil
}

// setupStaticMembers sets up static properties and methods on the constructor function
func (c *Compiler) setupStaticMembers(node *parser.ClassDeclaration, constructorReg Register) errors.PaseratiError {
	debugPrintf("// DEBUG setupStaticMembers: Setting up static members for class '%s'\n", node.Name.Value)

	// Add static properties
	// Note: We pass the property index so we can use pre-computed keys from computedFieldKeyVars
	for i, property := range node.Body.Properties {
		if property.IsStatic && !property.IsDeclare {
			err := c.addStaticProperty(property, constructorReg, i)
			if err != nil {
				return err
			}
		}
	}

	// Execute static initializer blocks
	// These run with `this` bound to the constructor function
	for _, block := range node.Body.StaticInitializers {
		err := c.executeStaticInitializer(block, constructorReg)
		if err != nil {
			return err
		}
	}

	// Collect static private accessors (grouped by field name for getter+setter pairing)
	type staticPrivateAccessorInfo struct {
		getter *parser.MethodDefinition
		setter *parser.MethodDefinition
	}
	staticPrivateAccessors := make(map[string]*staticPrivateAccessorInfo)

	// Add static methods (including getters/setters, but handle private methods specially)
	for _, method := range node.Body.Methods {
		if method.IsStatic && method.Kind != "constructor" {
			// Check if this is a private static method
			methodName := c.extractPropertyName(method.Key)
			isPrivate := len(methodName) > 0 && methodName[0] == '#'

			if method.Kind == "getter" {
				if isPrivate {
					fieldName := methodName[1:]
					info := staticPrivateAccessors[fieldName]
					if info == nil {
						info = &staticPrivateAccessorInfo{}
						staticPrivateAccessors[fieldName] = info
					}
					info.getter = method
				} else {
					err := c.addStaticGetter(method, constructorReg)
					if err != nil {
						return err
					}
				}
			} else if method.Kind == "setter" {
				if isPrivate {
					fieldName := methodName[1:]
					info := staticPrivateAccessors[fieldName]
					if info == nil {
						info = &staticPrivateAccessorInfo{}
						staticPrivateAccessors[fieldName] = info
					}
					info.setter = method
				} else {
					err := c.addStaticSetter(method, constructorReg)
					if err != nil {
						return err
					}
				}
			} else if isPrivate {
				// Private static method - store as private field on constructor
				err := c.addStaticPrivateMethod(method, constructorReg)
				if err != nil {
					return err
				}
			} else {
				err := c.addStaticMethod(method, constructorReg)
				if err != nil {
					return err
				}
			}
		}
	}

	// Emit static private accessor setup (getters/setters paired by field name)
	for fieldName, info := range staticPrivateAccessors {
		err := c.addStaticPrivateAccessor(fieldName, info.getter, info.setter, constructorReg)
		if err != nil {
			return err
		}
	}

	// Store instance private methods on the constructor for sharing across instances
	// Per ECMAScript spec, private methods should be the same function object for all instances
	// We compile them once here and store with a special key prefix "__ipm_"
	for _, method := range node.Body.Methods {
		if method.Kind != "constructor" && !method.IsStatic {
			methodName := c.extractPropertyName(method.Key)
			if len(methodName) > 0 && methodName[0] == '#' {
				// Skip private getters/setters - they have their own handling
				if method.Kind == "getter" || method.Kind == "setter" {
					continue
				}

				// Compile the instance private method and store on constructor
				err := c.storeInstancePrivateMethodOnConstructor(method, constructorReg)
				if err != nil {
					return err
				}
			}
		}
	}

	debugPrintf("// DEBUG setupStaticMembers: Static members setup complete for class '%s'\n", node.Name.Value)
	return nil
}

// storeInstancePrivateMethodOnConstructor compiles an instance private method and stores it
// on the constructor for sharing across all instances. Per ECMAScript spec, private methods
// should return the same function object for all instances of the class.
func (c *Compiler) storeInstancePrivateMethodOnConstructor(method *parser.MethodDefinition, constructorReg Register) errors.PaseratiError {
	methodName := c.extractPropertyName(method.Key)
	debugPrintf("// DEBUG storeInstancePrivateMethodOnConstructor: Storing instance private method '%s' on constructor\n", methodName)

	// Compile the method function with correct name hint
	// All class code is strict mode per ECMAScript spec
	funcConstIndex, freeSymbols, err := c.compileFunctionLiteralStrict(method.Value, methodName)
	if err != nil {
		return err
	}

	// Create closure for method
	methodReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(methodReg)
	c.emitClosure(methodReg, funcConstIndex, method.Value, freeSymbols)

	// Store on constructor using special key prefix "__ipm_" (instance private method)
	// This allows us to retrieve it during instance creation
	fieldName := methodName[1:] // Strip the # prefix
	brandedKey := c.getPrivateFieldKey(fieldName)
	storageKey := "__ipm_" + brandedKey
	storageKeyIdx := c.chunk.AddConstant(vm.String(storageKey))
	c.emitSetProp(constructorReg, methodReg, storageKeyIdx, method.Token.Line)

	debugPrintf("// DEBUG storeInstancePrivateMethodOnConstructor: Method '%s' stored with key '%s'\n", methodName, storageKey)
	return nil
}

// executeStaticInitializer executes a static initializer block with `this` bound to the constructor
func (c *Compiler) executeStaticInitializer(block *parser.BlockStatement, constructorReg Register) errors.PaseratiError {
	debugPrintf("// DEBUG executeStaticInitializer: Executing static initializer block\n")

	// Create a function literal wrapping the static initializer block
	// This function will be called with the constructor as `this`
	wrapperFunc := &parser.FunctionLiteral{
		Token:      block.Token,
		Name:       nil,
		Parameters: []*parser.Parameter{},
		Body:       block,
	}

	// Compile the wrapper function
	funcConstIndex, freeSymbols, err := c.compileFunctionLiteralStrict(wrapperFunc, "__static_init__")
	if err != nil {
		return err
	}

	// Allocate register for the function
	funcReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(funcReg)

	// Emit closure (handles both closures and simple functions)
	c.emitClosure(funcReg, funcConstIndex, wrapperFunc, freeSymbols)

	// Call the function with constructor as `this`
	// Use OpCallMethod which binds `this` to constructorReg
	resultReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(resultReg)

	// Call: funcReg.call(constructorReg) with 0 arguments
	// OpCallMethod signature: emitCallMethod(dest, funcReg, thisReg, argCount, line)
	c.emitCallMethod(resultReg, funcReg, constructorReg, 0, block.Token.Line)

	debugPrintf("// DEBUG executeStaticInitializer: Static initializer block executed\n")
	return nil
}

// addStaticProperty compiles a static property and adds it to the constructor
func (c *Compiler) addStaticProperty(property *parser.PropertyDefinition, constructorReg Register, propertyIndex int) errors.PaseratiError {
	propertyName := c.extractPropertyName(property.Key)
	debugPrintf("// DEBUG addStaticProperty: Adding static property '%s' (index %d)\n", propertyName, propertyIndex)

	// Allocate a register for the property value
	valueReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(valueReg)

	// Compile the property value (if it has an initializer)
	// Per ECMAScript spec (DefineField step 7), if the initializer is an anonymous function,
	// set its name to the field name
	isAnonymousFunction := false
	if property.Value != nil {
		// Check if the initializer is an anonymous function (for SetFunctionName)
		if funcLit, ok := property.Value.(*parser.FunctionLiteral); ok && funcLit.Name == nil {
			isAnonymousFunction = true
		} else if _, ok := property.Value.(*parser.ArrowFunctionLiteral); ok {
			isAnonymousFunction = true
		}

		// Per ECMAScript, static field initializers are evaluated with `this` = class constructor
		// We wrap the initializer in a function and call it with `this` = constructor
		// This ensures arrow functions capture the correct `this` value
		wrapperFunc := &parser.FunctionLiteral{
			Token:      property.Token,
			Name:       nil,
			Parameters: []*parser.Parameter{},
			Body: &parser.BlockStatement{
				Token: property.Token,
				Statements: []parser.Statement{
					&parser.ReturnStatement{
						Token:       property.Token,
						ReturnValue: property.Value,
					},
				},
			},
		}

		// Compile the wrapper function
		funcConstIndex, freeSymbols, err := c.compileFunctionLiteralStrict(wrapperFunc, "__static_field_init__")
		if err != nil {
			return err
		}

		// Create closure for the initializer function
		funcReg := c.regAlloc.Alloc()
		defer c.regAlloc.Free(funcReg)
		c.emitClosure(funcReg, funcConstIndex, wrapperFunc, freeSymbols)

		// Call the initializer with `this` = constructor, result in valueReg
		c.emitOpCode(vm.OpCallMethod, property.Token.Line)
		c.emitByte(byte(valueReg))       // Destination register
		c.emitByte(byte(funcReg))        // Function register
		c.emitByte(byte(constructorReg)) // This register (constructor)
		c.emitByte(0)                    // Argument count (0)

		// Per ECMAScript DefineField step 7: if IsAnonymousFunctionDefinition is true,
		// set the function's name to the field name
		if isAnonymousFunction {
			c.emitSetFunctionName(valueReg, propertyName, property.Token.Line)
		}
	} else {
		// No initializer, use undefined
		c.emitLoadUndefined(valueReg, property.Token.Line)
	}

	// Check if this is a private field (ECMAScript # field)
	if len(propertyName) > 0 && propertyName[0] == '#' {
		// Private static field - strip the # and use OpDefinePrivateField
		fieldName := propertyName[1:]
		// Use branded key to distinguish private fields with same name in different classes
		brandedKey := c.getPrivateFieldKey(fieldName)
		propertyNameIdx := c.chunk.AddConstant(vm.String(brandedKey))
		c.emitDefinePrivateField(constructorReg, valueReg, propertyNameIdx, property.Token.Line)
		debugPrintf("// DEBUG addStaticProperty: Static private field '%s' added to constructor\n", propertyName)
	} else if _, isComputed := property.Key.(*parser.ComputedPropertyName); isComputed {
		// Computed property key - use the pre-computed key from preEvaluateComputedFieldKeys
		// The key was already evaluated in declaration order at class definition time
		varName, hasPreComputed := c.computedFieldKeyVars[propertyIndex]
		if !hasPreComputed {
			pos := errors.Position{Line: property.Token.Line, Column: property.Token.Column}
			return errors.NewCompileError(pos, "Internal error: missing pre-computed key for static field")
		}

		// Look up the pre-computed key variable
		symbol, _, exists := c.currentSymbolTable.Resolve(varName)
		if !exists {
			pos := errors.Position{Line: property.Token.Line, Column: property.Token.Column}
			return errors.NewCompileError(pos, "Internal error: pre-computed key variable not found")
		}

		// Use the pre-computed key register
		keyReg := symbol.Register

		// Emit OpSetIndex: constructorReg[keyReg] = valueReg
		c.emitOpCode(vm.OpSetIndex, property.Token.Line)
		c.emitByte(byte(constructorReg)) // Object register
		c.emitByte(byte(keyReg))         // Key register (pre-computed)
		c.emitByte(byte(valueReg))       // Value register
		debugPrintf("// DEBUG addStaticProperty: Static computed property (key from %s) added to constructor\n", varName)
	} else {
		// Regular static property - use OpSetProp
		propertyNameIdx := c.chunk.AddConstant(vm.String(propertyName))
		c.emitSetProp(constructorReg, valueReg, propertyNameIdx, property.Token.Line)
		debugPrintf("// DEBUG addStaticProperty: Static property '%s' added to constructor\n", propertyName)
	}

	return nil
}

// addStaticMethod compiles a static method and adds it to the constructor
func (c *Compiler) addStaticMethod(method *parser.MethodDefinition, constructorReg Register) errors.PaseratiError {
	debugPrintf("// DEBUG addStaticMethod: Adding static method '%s'\n", c.extractPropertyName(method.Key))

	// Compile the method function (static methods don't have `this` context)
	// Static methods are still strict mode per ECMAScript spec (class bodies are strict)
	nameHint := c.extractPropertyName(method.Key)
	funcConstIndex, freeSymbols, err := c.compileFunctionLiteralStrict(method.Value, nameHint)
	if err != nil {
		return err
	}

	// Create closure for method
	methodReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(methodReg)
	c.emitClosure(methodReg, funcConstIndex, method.Value, freeSymbols)

	// Apply static method decorators (if any)
	if len(method.Decorators) > 0 && c.currentClassDecorators != nil {
		decs := c.getMethodDecorators(method, c.currentClassDecorators)
		if err := c.applyMethodDecorators(decs, methodReg, method); err != nil {
			return err
		}
	}

	// Set constructor[methodName] = methodFunction
	// Handle computed property names dynamically
	if computedKey, isComputed := method.Key.(*parser.ComputedPropertyName); isComputed {
		// For computed properties, use OpDefineMethodComputed to set [[HomeObject]]
		keyReg := c.regAlloc.Alloc()
		defer c.regAlloc.Free(keyReg)
		_, err := c.compileNode(computedKey.Expr, keyReg)
		if err != nil {
			return err
		}
		// Use OpDefineMethodComputed for dynamic property access with [[HomeObject]]
		c.emitOpCode(vm.OpDefineMethodComputed, method.Token.Line)
		c.emitByte(byte(constructorReg)) // Object register
		c.emitByte(byte(methodReg))      // Value register (method function)
		c.emitByte(byte(keyReg))         // Key register (computed at runtime)
	} else {
		// Use OpDefineMethod for static methods to create non-enumerable property
		// (per ECMAScript, class methods have enumerable: false)
		methodNameIdx := c.chunk.AddConstant(vm.String(c.extractPropertyName(method.Key)))
		c.emitDefineMethod(constructorReg, methodReg, methodNameIdx, method.Token.Line)
	}

	debugPrintf("// DEBUG addStaticMethod: Static method '%s' added to constructor\n", c.extractPropertyName(method.Key))
	return nil
}

// addStaticPrivateMethod compiles a static private method and adds it as a private field on the constructor
func (c *Compiler) addStaticPrivateMethod(method *parser.MethodDefinition, constructorReg Register) errors.PaseratiError {
	methodName := c.extractPropertyName(method.Key)
	debugPrintf("// DEBUG addStaticPrivateMethod: Adding static private method '%s'\n", methodName)

	// Compile the method function (static methods don't have `this` context)
	// All class code is strict mode per ECMAScript spec
	nameHint := methodName
	funcConstIndex, freeSymbols, err := c.compileFunctionLiteralStrict(method.Value, nameHint)
	if err != nil {
		return err
	}

	// Create closure for method
	methodReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(methodReg)
	c.emitClosure(methodReg, funcConstIndex, method.Value, freeSymbols)

	// Store as private method on constructor: constructor.#method = methodFunction
	// Methods are not writable - attempts to assign will throw TypeError
	// Strip the # prefix for storage
	fieldName := methodName[1:]
	// Use branded key to distinguish private fields with same name in different classes
	brandedKey := c.getPrivateFieldKey(fieldName)
	methodNameIdx := c.chunk.AddConstant(vm.String(brandedKey))
	c.emitSetPrivateMethod(constructorReg, methodReg, methodNameIdx, method.Token.Line)

	debugPrintf("// DEBUG addStaticPrivateMethod: Static private method '%s' stored as private method\n", methodName)
	return nil
}

// addStaticGetter compiles a static getter and adds it to the constructor
func (c *Compiler) addStaticGetter(method *parser.MethodDefinition, constructorReg Register) errors.PaseratiError {
	debugPrintf("// DEBUG addStaticGetter: Adding static getter '%s' to constructor\n", c.extractPropertyName(method.Key))

	// Compile the getter function (static getters don't have `this` context)
	// All class code is strict mode per ECMAScript spec
	nameHint := "get " + c.extractPropertyName(method.Key)
	funcConstIndex, freeSymbols, err := c.compileFunctionLiteralStrict(method.Value, nameHint)
	if err != nil {
		return err
	}

	// Create closure for getter
	getterReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(getterReg)
	c.emitClosure(getterReg, funcConstIndex, method.Value, freeSymbols)

	// Apply static getter decorators (if any)
	if len(method.Decorators) > 0 && c.currentClassDecorators != nil {
		decs := c.getMethodDecorators(method, c.currentClassDecorators)
		if err := c.applyMethodDecorators(decs, getterReg, method); err != nil {
			return err
		}
	}

	// Undefined setter
	setterReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(setterReg)
	c.emitLoadUndefined(setterReg, method.Token.Line)

	// Check if property name is computed
	if computedKey, isComputed := method.Key.(*parser.ComputedPropertyName); isComputed {
		// For computed properties, evaluate the key expression at runtime
		keyReg := c.regAlloc.Alloc()
		defer c.regAlloc.Free(keyReg)
		_, err := c.compileNode(computedKey.Expr, keyReg)
		if err != nil {
			return err
		}
		// Use OpDefineAccessorDynamic for runtime-computed property name
		c.emitDefineAccessorDynamic(constructorReg, getterReg, setterReg, keyReg, false, method.Token.Line)
		debugPrintf("// DEBUG addStaticGetter: Static getter with computed key defined on constructor\n")
	} else {
		// For literal property names, use constant-based OpDefineAccessor (faster)
		propName := c.extractPropertyName(method.Key)
		nameIdx := c.chunk.AddConstant(vm.String(propName))
		c.emitDefineAccessor(constructorReg, getterReg, setterReg, nameIdx, false, method.Token.Line)
		debugPrintf("// DEBUG addStaticGetter: Static getter '%s' defined on constructor\n", propName)
	}

	return nil
}

// addStaticSetter compiles a static setter and adds it to the constructor
func (c *Compiler) addStaticSetter(method *parser.MethodDefinition, constructorReg Register) errors.PaseratiError {
	debugPrintf("// DEBUG addStaticSetter: Adding static setter '%s' to constructor\n", c.extractPropertyName(method.Key))

	// Compile the setter function (static setters don't have `this` context)
	// All class code is strict mode per ECMAScript spec
	nameHint := "set " + c.extractPropertyName(method.Key)
	funcConstIndex, freeSymbols, err := c.compileFunctionLiteralStrict(method.Value, nameHint)
	if err != nil {
		return err
	}

	// Create closure for setter
	setterReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(setterReg)
	c.emitClosure(setterReg, funcConstIndex, method.Value, freeSymbols)

	// Apply static setter decorators (if any)
	if len(method.Decorators) > 0 && c.currentClassDecorators != nil {
		decs := c.getMethodDecorators(method, c.currentClassDecorators)
		if err := c.applyMethodDecorators(decs, setterReg, method); err != nil {
			return err
		}
	}

	// Undefined getter
	getterReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(getterReg)
	c.emitLoadUndefined(getterReg, method.Token.Line)

	// Check if property name is computed
	if computedKey, isComputed := method.Key.(*parser.ComputedPropertyName); isComputed {
		// For computed properties, evaluate the key expression at runtime
		keyReg := c.regAlloc.Alloc()
		defer c.regAlloc.Free(keyReg)
		_, err := c.compileNode(computedKey.Expr, keyReg)
		if err != nil {
			return err
		}
		// Use OpDefineAccessorDynamic for runtime-computed property name
		c.emitDefineAccessorDynamic(constructorReg, getterReg, setterReg, keyReg, false, method.Token.Line)
		debugPrintf("// DEBUG addStaticSetter: Static setter with computed key defined on constructor\n")
	} else {
		// For literal property names, use constant-based OpDefineAccessor (faster)
		propName := c.extractPropertyName(method.Key)
		nameIdx := c.chunk.AddConstant(vm.String(propName))
		c.emitDefineAccessor(constructorReg, getterReg, setterReg, nameIdx, false, method.Token.Line)
		debugPrintf("// DEBUG addStaticSetter: Static setter '%s' defined on constructor\n", propName)
	}

	return nil
}

// addStaticPrivateAccessor compiles a static private getter/setter pair and stores them
// as private accessors on the constructor function using OpSetPrivateAccessor.
func (c *Compiler) addStaticPrivateAccessor(fieldName string, getter *parser.MethodDefinition, setter *parser.MethodDefinition, constructorReg Register) errors.PaseratiError {
	debugPrintf("// DEBUG addStaticPrivateAccessor: Adding static private accessor '%s'\n", fieldName)

	var line int

	// Compile getter closure (or undefined)
	getterReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(getterReg)
	if getter != nil {
		line = getter.Token.Line
		nameHint := "get #" + fieldName
		funcConstIndex, freeSymbols, err := c.compileFunctionLiteralStrict(getter.Value, nameHint)
		if err != nil {
			return err
		}
		c.emitClosure(getterReg, funcConstIndex, getter.Value, freeSymbols)
	} else {
		c.emitLoadUndefined(getterReg, 0)
	}

	// Compile setter closure (or undefined)
	setterReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(setterReg)
	if setter != nil {
		if line == 0 {
			line = setter.Token.Line
		}
		nameHint := "set #" + fieldName
		funcConstIndex, freeSymbols, err := c.compileFunctionLiteralStrict(setter.Value, nameHint)
		if err != nil {
			return err
		}
		c.emitClosure(setterReg, funcConstIndex, setter.Value, freeSymbols)
	} else {
		c.emitLoadUndefined(setterReg, 0)
	}

	// Get branded key for private field storage
	brandedKey := c.getPrivateFieldKey(fieldName)
	nameIdx := c.chunk.AddConstant(vm.String(brandedKey))

	// Emit OpSetPrivateAccessor on the constructor register
	c.emitOpCode(vm.OpSetPrivateAccessor, line)
	c.emitByte(byte(constructorReg))
	c.emitByte(byte(getterReg))
	c.emitByte(byte(setterReg))
	c.emitUint16(nameIdx)

	debugPrintf("// DEBUG addStaticPrivateAccessor: Static private accessor '%s' stored on constructor\n", fieldName)
	return nil
}

// createInheritedPrototype creates a prototype that inherits from the parent class
func (c *Compiler) createInheritedPrototype(superClassName string, prototypeReg Register) errors.PaseratiError {
	// Look up the parent class constructor
	var parentConstructorReg Register
	var needToFree bool

	// Try to resolve the parent class
	if symbol, definingTable, exists := c.currentSymbolTable.Resolve(superClassName); exists {
		// Check if symbol should be loaded from spill slot
		if symbol.IsSpilled {
			parentConstructorReg = c.regAlloc.Alloc()
			needToFree = true
			c.emitLoadSpill(parentConstructorReg, symbol.SpillIndex, 0)
		} else if symbol.IsGlobal {
			// Global scope - load from global
			parentConstructorReg = c.regAlloc.Alloc()
			needToFree = true
			c.emitGetGlobal(parentConstructorReg, symbol.GlobalIndex, 0)
		} else {
			// Check if the symbol is in an outer function's scope (closure case)
			isLocal := definingTable == c.currentSymbolTable
			if !isLocal && c.enclosing != nil && c.isDefinedInEnclosingCompiler(definingTable) {
				// Variable is in an outer function scope - use closure mechanism
				parentConstructorReg = c.regAlloc.Alloc()
				needToFree = true
				freeVarIndex := c.addFreeSymbol(nil, &symbol)
				c.emitLoadFree(parentConstructorReg, freeVarIndex, 0)
			} else {
				// Local scope - use register directly
				parentConstructorReg = symbol.Register
				needToFree = false
			}
		}
	} else {
		return NewCompileError(nil, fmt.Sprintf("parent class '%s' not found", superClassName))
	}

	if needToFree {
		defer c.regAlloc.Free(parentConstructorReg)
	}

	// Modern JavaScript inheritance: use Object.create(Parent.prototype)
	// This avoids calling the parent constructor during class setup
	//
	// Steps:
	// 1. Get Parent.prototype
	// 2. Call Object.create(Parent.prototype)

	// Get Parent.prototype
	parentProtoReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(parentProtoReg)

	prototypeNameIdx := c.chunk.AddConstant(vm.String("prototype"))
	c.emitGetProp(parentProtoReg, parentConstructorReg, prototypeNameIdx, 0)

	// Call Object.create(parentPrototype)
	// Load Object.create function
	objectCreateReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(objectCreateReg)

	// Get global Object
	objectGlobalIdx := c.GetOrAssignGlobalIndex("Object")
	objectReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(objectReg)
	c.emitGetGlobal(objectReg, objectGlobalIdx, 0)

	// Get Object.create
	createNameIdx := c.chunk.AddConstant(vm.String("create"))
	c.emitGetProp(objectCreateReg, objectReg, createNameIdx, 0)

	// Call Object.create(parentPrototype)
	// Allocate contiguous registers: [function, arg]
	callRegs := c.regAlloc.AllocContiguous(2)
	defer func() {
		c.regAlloc.Free(callRegs)
		c.regAlloc.Free(callRegs + 1)
	}()

	c.emitMove(callRegs, objectCreateReg, 0)
	c.emitMove(callRegs+1, parentProtoReg, 0)
	c.emitCall(prototypeReg, callRegs, 1, 0)

	debugPrintf("// DEBUG createInheritedPrototype: Created inherited prototype from '%s' using Object.create\n", superClassName)
	return nil
}

// createInheritedPrototypeFromReg creates a prototype via Object.create(parentConstructor.prototype)
// using an already-compiled superclass constructor register (for complex extends expressions)
func (c *Compiler) createInheritedPrototypeFromReg(parentConstructorReg Register, prototypeReg Register, line int) errors.PaseratiError {
	// Get Parent.prototype
	parentProtoReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(parentProtoReg)

	prototypeNameIdx := c.chunk.AddConstant(vm.String("prototype"))
	c.emitGetProp(parentProtoReg, parentConstructorReg, prototypeNameIdx, line)

	// Call Object.create(parentPrototype)
	objectCreateReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(objectCreateReg)

	objectGlobalIdx := c.GetOrAssignGlobalIndex("Object")
	objectReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(objectReg)
	c.emitGetGlobal(objectReg, objectGlobalIdx, line)

	createNameIdx := c.chunk.AddConstant(vm.String("create"))
	c.emitGetProp(objectCreateReg, objectReg, createNameIdx, line)

	callRegs := c.regAlloc.AllocContiguous(2)
	defer func() {
		c.regAlloc.Free(callRegs)
		c.regAlloc.Free(callRegs + 1)
	}()

	c.emitMove(callRegs, objectCreateReg, line)
	c.emitMove(callRegs+1, parentProtoReg, line)
	c.emitCall(prototypeReg, callRegs, 1, line)

	return nil
}

// createInheritedPrototypeFromCachedProto creates a prototype via Object.create(cachedProto)
// using an already-retrieved prototype value (cached from OpValidateSuperclass).
// This avoids duplicate access to the superclass's .prototype property.
func (c *Compiler) createInheritedPrototypeFromCachedProto(cachedProtoReg Register, prototypeReg Register, line int) {
	// Call Object.create(cachedProtoReg)
	objectCreateReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(objectCreateReg)

	objectGlobalIdx := c.GetOrAssignGlobalIndex("Object")
	objectReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(objectReg)
	c.emitGetGlobal(objectReg, objectGlobalIdx, line)

	createNameIdx := c.chunk.AddConstant(vm.String("create"))
	c.emitGetProp(objectCreateReg, objectReg, createNameIdx, line)

	callRegs := c.regAlloc.AllocContiguous(2)
	defer func() {
		c.regAlloc.Free(callRegs)
		c.regAlloc.Free(callRegs + 1)
	}()

	c.emitMove(callRegs, objectCreateReg, line)
	c.emitMove(callRegs+1, cachedProtoReg, line)
	c.emitCall(prototypeReg, callRegs, 1, line)
}

// compileFunctionLiteralWithThisClass compiles a function literal in a specific class context with `this` type information
// Class methods are always compiled in strict mode per ECMAScript spec
func (c *Compiler) compileFunctionLiteralWithThisClass(node *parser.FunctionLiteral, nameHint string, className string) (uint16, []*Symbol, errors.PaseratiError) {
	// Get the class instance type from the type checker
	var thisType *types.ObjectType = nil
	if c.typeChecker != nil {
		// Try to get the class instance type for the specific class
		if classType, exists := c.typeChecker.GetEnvironment().ResolveType(className); exists {
			if objType, ok := classType.(*types.ObjectType); ok && objType.IsClassInstance() {
				thisType = objType
				if debugCompiler {
					debugPrintf("// DEBUG compileFunctionLiteralWithThisClass: Found class instance type for '%s': %s\n", className, thisType.String())
				}
			}
		}
	}

	// If we found the class instance type, set it on ThisExpression nodes during compilation
	if thisType != nil {
		// Set the this type context for the function compilation
		// compileFunctionLiteralWithThisType already uses strict mode
		return c.compileFunctionLiteralWithThisType(node, nameHint, thisType)
	}

	// Fall back to strict compilation if no class context (class methods are always strict)
	debugPrintf("// DEBUG compileFunctionLiteralWithThisClass: No class instance type found for '%s', falling back to strict compilation\n", className)
	return c.compileFunctionLiteralStrict(node, nameHint)
}

// compileFunctionLiteralWithThisType compiles a function literal with a specific `this` type
func (c *Compiler) compileFunctionLiteralWithThisType(node *parser.FunctionLiteral, nameHint string, thisType *types.ObjectType) (uint16, []*Symbol, errors.PaseratiError) {
	// First, set the computed type on any ThisExpression nodes in the function body
	c.setThisTypeOnNodes(node.Body, thisType)

	// Compile as a method with strict mode (class methods are always strict per ECMAScript spec)
	// This marks the function as having a [[HomeObject]] for super property access
	return c.compileFunctionLiteralAsMethod(node, nameHint)
}

// setThisTypeOnNodes walks the AST and sets the computed type on ThisExpression nodes
func (c *Compiler) setThisTypeOnNodes(node parser.Node, thisType *types.ObjectType) {
	if node == nil {
		return
	}

	switch n := node.(type) {
	case *parser.ThisExpression:
		n.SetComputedType(thisType)
		if debugCompiler {
			debugPrintf("// DEBUG setThisTypeOnNodes: Set type on ThisExpression: %s\n", thisType.String())
		}

	case *parser.BlockStatement:
		for _, stmt := range n.Statements {
			c.setThisTypeOnNodes(stmt, thisType)
		}

	case *parser.ExpressionStatement:
		c.setThisTypeOnNodes(n.Expression, thisType)

	case *parser.ReturnStatement:
		if n.ReturnValue != nil {
			c.setThisTypeOnNodes(n.ReturnValue, thisType)
		}

	case *parser.IfStatement:
		c.setThisTypeOnNodes(n.Condition, thisType)
		c.setThisTypeOnNodes(n.Consequence, thisType)
		if n.Alternative != nil {
			c.setThisTypeOnNodes(n.Alternative, thisType)
		}

	case *parser.MemberExpression:
		c.setThisTypeOnNodes(n.Object, thisType)
		c.setThisTypeOnNodes(n.Property, thisType)

	case *parser.CallExpression:
		c.setThisTypeOnNodes(n.Function, thisType)
		for _, arg := range n.Arguments {
			c.setThisTypeOnNodes(arg, thisType)
		}

	case *parser.AssignmentExpression:
		c.setThisTypeOnNodes(n.Left, thisType)
		c.setThisTypeOnNodes(n.Value, thisType)

	case *parser.InfixExpression:
		c.setThisTypeOnNodes(n.Left, thisType)
		c.setThisTypeOnNodes(n.Right, thisType)

	case *parser.TemplateLiteral:
		for _, part := range n.Parts {
			c.setThisTypeOnNodes(part, thisType)
		}

		// Add more cases as needed for other node types that might contain ThisExpressions
	}
}
