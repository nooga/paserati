package checker

import (
	"fmt"
	"sort"
	"strings"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// deferredMethodBodyCheck stores the information needed to check class method bodies
// after function hoisting is complete (Pass 2), so that type predicate functions
// and other hoisted functions are available during method body type checking.
type deferredMethodBodyCheck struct {
	className    string
	body         *parser.ClassBody
	instanceType *types.ObjectType
	env          *Environment // The environment that was active during class processing
	// classContext is the access context around the class, so a class
	// nested in another's body still sees the outer class's private names.
	classContext *types.AccessContext
	// strict is set for classes whose enclosing scopes are all hoisted by the
	// time the deferred check runs, so unresolved names are real errors.
	strict bool
	// run, when set, replaces the class method body check: it is deferred
	// namespace body work (see checkNamespaceDeclaration).
	run func()
}

// getMethodKeyString returns a normalized string key for a statically known class member name.
// Dynamic computed names return false so overload validation does not collapse unrelated
// members onto the same placeholder key.
func getMethodKeyString(key parser.Expression) (string, bool) {
	switch k := key.(type) {
	case *parser.Identifier:
		return k.Value, true
	case *parser.StringLiteral:
		return k.Value, true
	case *parser.NumberLiteral:
		return jsNumberKey(k.Value), true
	case *parser.ComputedPropertyName:
		switch e := k.Expr.(type) {
		case *parser.StringLiteral:
			return e.Value, true
		case *parser.NumberLiteral:
			return jsNumberKey(e.Value), true
		}
		return wellKnownSymbolKey(k.Expr)
	}
	return "", false
}

// countRequiredParams returns the number of required (non-optional, non-default) parameters.
func countRequiredParams(params []*parser.Parameter) int {
	count := 0
	for _, p := range params {
		if !p.IsThis && !p.Optional && p.DefaultValue == nil {
			count++
		}
	}
	return count
}

// validateOverloadImplementations checks that every constructor/method overload signature
// has a matching implementation, and that constructor overloads are compatible with their impl.
func (c *Checker) validateOverloadImplementations(body *parser.ClassBody) {
	if body == nil {
		return
	}

	// --- Constructor overloads ---
	hasConstructorImpl := false
	var constructorImpl *parser.MethodDefinition
	for _, method := range body.Methods {
		if method.Kind == "constructor" {
			hasConstructorImpl = true
			constructorImpl = method
			break
		}
	}

	if len(body.ConstructorSigs) > 0 {
		if !hasConstructorImpl {
			for _, sig := range body.ConstructorSigs {
				c.addErrorWithCode(sig, errors.TS2390, "Constructor implementation is missing.")
			}
		} else if constructorImpl != nil && constructorImpl.Value != nil {
			// TS2394: check overload sig compatibility with implementation
			implRequired := countRequiredParams(constructorImpl.Value.Parameters)
			implHasRest := constructorImpl.Value.RestParameter != nil
			for _, sig := range body.ConstructorSigs {
				if sig.RestParameter != nil {
					continue // rest sig is variadic, skip count check
				}
				sigCount := len(sig.Parameters)
				if !implHasRest && sigCount < implRequired {
					c.addErrorWithCode(sig, errors.TS2394, "This overload signature is not compatible with its implementation signature.")
				}
			}
		}
	}

	// --- Method overloads ---
	// Build set of method implementation key names; detect duplicates (TS2393)
	// Use "static/instance:kind:name" as key to distinguish static from instance
	// and getter/setter from regular methods.
	implNames := make(map[string]bool)
	seenNames := make(map[string]bool) // for duplicate detection
	for _, method := range body.Methods {
		if method.Kind != "constructor" && method.Key != nil {
			name, isKnownName := getMethodKeyString(method.Key)
			if !isKnownName {
				continue
			}
			staticPrefix := "i:"
			if method.IsStatic {
				staticPrefix = "s:"
			}
			implNames[name] = true
			implNames[staticPrefix+name] = true
			kindKey := staticPrefix + method.Kind + ":" + name
			if seenNames[kindKey] && !method.IsAbstract {
				c.redeclarationReportedByBinder()
			}
			seenNames[kindKey] = true
		}
	}

	for _, sig := range body.MethodSigs {
		if sig.IsAbstract || sig.Optional || sig.Key == nil {
			continue
		}
		name, isKnownName := getMethodKeyString(sig.Key)
		if !isKnownName {
			continue
		}
		hasImpl := implNames[name]
		if c.tscCompat {
			// Static and instance members are different symbols.
			staticPrefix := "i:"
			if sig.IsStatic {
				staticPrefix = "s:"
			}
			hasImpl = implNames[staticPrefix+name]
		}
		if !hasImpl {
			// Only the last signature of a run of overloads is reported.
			if next, ok := nextClassMemberAfter(body, sig).(*parser.MethodSignature); ok && next.IsStatic == sig.IsStatic {
				if nextName, ok := getMethodKeyString(next.Key); ok && nextName == name {
					continue
				}
			}
			if c.tscCompat {
				// reportImplementationExpectedError: the next member is the
				// same method on the other side (static/instance).
				var nextKey parser.Expression
				nextStatic := false
				switch next := nextClassMemberAfter(body, sig).(type) {
				case *parser.MethodSignature:
					nextKey, nextStatic = next.Key, next.IsStatic
				case *parser.MethodDefinition:
					if next.Kind == "method" {
						nextKey, nextStatic = next.Key, next.IsStatic
					}
				}
				if nextKey != nil && nextStatic != sig.IsStatic {
					if nextName, ok := getMethodKeyString(nextKey); ok && nextName == name {
						if sig.IsStatic {
							c.addErrorWithCode(nextKey, "TS2387", "Function overload must be static.")
						} else {
							c.addErrorWithCode(nextKey, "TS2388", "Function overload must not be static.")
						}
						continue
					}
				}
			}
			if next := nextClassMethodAfter(body, sig); next != nil && next.Kind == "method" && next.Value != nil && next.Value.Body != nil {
				if nextName, ok := getMethodKeyString(next.Key); ok && nextName != name {
					c.addErrorWithCode(next.Key, errors.TS2389, fmt.Sprintf("Function implementation name must be '%s'.", name))
					continue
				}
			}
			c.addErrorWithCode(sig.Key, errors.TS2391, "Function implementation is missing or not immediately following the declaration.")
		}
	}
}

// isNonBindableDynamicName reports whether a member name is computed from an
// expression that is neither a literal nor a well-known symbol (Symbol.x,
// whose unique symbol type makes the name late-bindable).
func (c *Checker) isNonBindableDynamicName(key parser.Node) bool {
	cpn, ok := key.(*parser.ComputedPropertyName)
	if !ok {
		return false
	}
	switch e := cpn.Expr.(type) {
	case *parser.StringLiteral, *parser.NumberLiteral, *parser.TemplateLiteral:
		return false
	case *parser.PrefixExpression:
		if _, isNum := e.Right.(*parser.NumberLiteral); isNum && (e.Operator == "-" || e.Operator == "+") {
			return false
		}
	case *parser.MemberExpression:
		if obj, ok := e.Object.(*parser.Identifier); ok && obj.Value == "Symbol" {
			return false
		}
	}
	if cpn.Expr.GetComputedType() == nil {
		c.visit(cpn.Expr)
	}
	t := cpn.Expr.GetComputedType()
	// A name typed by a string or number literal binds the member.
	if lit, isLit := t.(*types.LiteralType); isLit && (lit.Value.IsNumber() || lit.Value.Type() == vm.TypeString) {
		return false
	}
	if _, constant := c.tryExtractConstantComputedPropertyName(cpn.Expr); constant {
		return false
	}
	if id, ok := cpn.Expr.(*parser.Identifier); ok {
		// A unique symbol (`const k = Symbol()`) binds it; a plain
		// `symbol` does not. Class members are typed before top-level
		// consts are, so look for the declaration itself.
		return c.program == nil || !constDeclaredAsSymbol(c.program.Statements, id.Value)
	}
	// A symbol-typed key (`const k = Symbol()`) is a unique symbol in tsc.
	if t != nil && strings.Contains(t.String(), "symbol") {
		return false
	}
	return true
}

// constDeclaredAsSymbol reports whether stmts declare `const name = Symbol(...)`.
func constDeclaredAsSymbol(stmts []parser.Statement, name string) bool {
	for _, st := range stmts {
		cs, ok := st.(*parser.ConstStatement)
		if !ok {
			continue
		}
		for _, d := range cs.Declarations {
			if d == nil || d.Name == nil || d.Name.Value != name {
				continue
			}
			// A `symbol` annotation widens it to a plain symbol.
			if d.TypeAnnotation != nil && d.TypeAnnotation.String() != "unique symbol" {
				return false
			}
			if call, ok := d.Value.(*parser.CallExpression); ok {
				if fn, ok := call.Function.(*parser.Identifier); ok && fn.Value == "Symbol" {
					return true
				}
			}
		}
	}
	return false
}

// nextClassMethodAfter returns the method that immediately follows sig in the
// class body, or nil when the next member is something else.
func nextClassMethodAfter(body *parser.ClassBody, sig *parser.MethodSignature) *parser.MethodDefinition {
	m, _ := nextClassMemberAfter(body, sig).(*parser.MethodDefinition)
	return m
}

// nextClassMemberAfter is the class member that follows sig in source order.
func nextClassMemberAfter(body *parser.ClassBody, sig *parser.MethodSignature) parser.Node {
	at := parser.GetTokenFromNode(sig).StartPos
	best, bestPos := parser.Node(nil), -1
	consider := func(n parser.Node) {
		if isNilNode(n) {
			return
		}
		if p := parser.GetTokenFromNode(n).StartPos; p > at && (bestPos < 0 || p < bestPos) {
			best, bestPos = n, p
		}
	}
	for _, m := range body.Methods {
		consider(m)
	}
	for _, p := range body.Properties {
		consider(p)
	}
	for _, s := range body.MethodSigs {
		consider(s)
	}
	return best
}

// extractPropertyName extracts the property name from a class member key
func (c *Checker) extractPropertyName(key parser.Expression) string {
	switch k := key.(type) {
	case *parser.Identifier:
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
			return jsNumberKey(literal.Value)
		} else {
			return fmt.Sprintf("__computed_%p", k.Expr)
		}
	case *parser.StringLiteral:
		return k.Value
	case *parser.NumberLiteral:
		return jsNumberKey(k.Value)
	default:
		return fmt.Sprintf("__unknown_%p", key)
	}
}

// tryExtractConstantComputedPropertyName attempts to extract a constant property name
// from a computed property expression, returning the name and whether it's constant
// signedNumberKey is the property name of a signed numeric literal key
// (`[-32700]`), as JavaScript's ToPropertyKey spells it.
func signedNumberKey(expr parser.Expression) (string, bool) {
	pre, ok := expr.(*parser.PrefixExpression)
	if !ok || (pre.Operator != "-" && pre.Operator != "+") {
		return "", false
	}
	num, ok := pre.Right.(*parser.NumberLiteral)
	if !ok {
		return "", false
	}
	if pre.Operator == "-" {
		return jsNumberKey(-num.Value), true
	}
	return jsNumberKey(num.Value), true
}

func (c *Checker) tryExtractConstantComputedPropertyName(expr parser.Expression) (string, bool) {
	switch e := expr.(type) {
	case *parser.StringLiteral:
		return e.Value, true
	case *parser.NumberLiteral:
		return jsNumberKey(e.Value), true
	case *parser.PrefixExpression:
		return signedNumberKey(e)
	case *parser.MemberExpression:
		// A well-known symbol (Symbol.iterator, Symbol.hasInstance, ...).
		if key, ok := wellKnownSymbolKey(e); ok {
			return key, true
		}
		return "", false
	case *parser.Identifier:
		// A constant whose type is a string or number literal names the
		// member statically.
		if t, _, ok := c.env.Resolve(e.Value); ok {
			if lit, isLit := t.(*types.LiteralType); isLit {
				switch lit.Value.Type() {
				case vm.TypeString:
					return lit.Value.ToString(), true
				case vm.TypeFloatNumber, vm.TypeIntegerNumber:
					return parser.CanonicalNumericName(lit.Value.ToString()), true
				}
			}
			return "", false
		}
		// Not bound yet: a top-level `const NAME = <literal>` written later
		// in pass order still names the member.
		if c.program != nil {
			for _, stmt := range c.program.Statements {
				cs, ok := stmt.(*parser.ConstStatement)
				if !ok {
					continue
				}
				for _, d := range cs.Declarations {
					if d == nil || d.Name == nil || d.Name.Value != e.Value || d.TypeAnnotation != nil {
						continue
					}
					switch v := d.Value.(type) {
					case *parser.StringLiteral:
						return v.Value, true
					case *parser.NumberLiteral:
						return parser.CanonicalNumericName(v.Token.Literal), true
					}
				}
			}
		}
		return "", false
	default:
		debugPrintf("// [Checker Class] Non-constant computed property expression: %T\n", expr)
		return "", false
	}
}

// wellKnownSymbolKey is the property key of a well-known symbol member,
// `Symbol.name`: the legacy __COMPUTED_PROPERTY__ for Symbol.iterator (the
// builtin iterables use it), "@@symbol:name" for the others, as object
// literals name them.
func wellKnownSymbolKey(expr parser.Expression) (string, bool) {
	m, ok := expr.(*parser.MemberExpression)
	if !ok {
		return "", false
	}
	obj, ok := m.Object.(*parser.Identifier)
	if !ok || obj.Value != "Symbol" {
		return "", false
	}
	prop, ok := m.Property.(*parser.Identifier)
	if !ok {
		return "", false
	}
	if prop.Value == "iterator" {
		return "__COMPUTED_PROPERTY__", true
	}
	return "@@symbol:" + prop.Value, true
}

// validateParamListBasic checks TS1015 (optional+default) and TS1016 (required after optional)
// on any parameter list.
func (c *Checker) validateParamListBasic(params []*parser.Parameter) {
	seenOptional := false
	for _, param := range params {
		if param.IsThis {
			continue
		}
		if param.Optional && param.DefaultValue != nil {
			c.addErrorWithCode(param.Name, errors.TS1015, "Parameter cannot have question mark and initializer.")
		}
		// Only `?` makes a parameter optional here: one with an initializer
		// may precede a required parameter (it just takes undefined).
		if seenOptional && !param.Optional && param.DefaultValue == nil {
			c.addErrorWithCode(param.Name, errors.TS1016, "A required parameter cannot follow an optional parameter.")
		}
		if param.Optional {
			seenOptional = true
		}
	}
}

// validateClassMemberConstraints checks for invalid modifier/structural combinations in class bodies.
func (c *Checker) validateClassMemberConstraints(body *parser.ClassBody) {
	if body == nil {
		return
	}
	if c.target() < 2015 {
		isPrivateName := func(key parser.Expression) bool {
			id, ok := key.(*parser.Identifier)
			return ok && strings.HasPrefix(id.Value, "#")
		}
		for _, prop := range body.Properties {
			if prop == nil || prop.Key == nil {
				continue
			}
			if isPrivateName(prop.Key) {
				c.addErrorWithCode(prop.Key, errors.TS18028, "Private identifiers are only available when targeting ECMAScript 2015 and higher.")
			} else if prop.IsAccessor && !prop.IsDeclare {
				c.addErrorWithCode(prop.Key, errors.TS18045, "Properties with the 'accessor' modifier are only available when targeting ECMAScript 2015 and higher.")
			}
		}
		for _, m := range body.Methods {
			if m != nil && isPrivateName(m.Key) {
				c.addErrorWithCode(m.Key, errors.TS18028, "Private identifiers are only available when targeting ECMAScript 2015 and higher.")
			}
		}
	}
	for _, method := range body.Methods {
		if method.Value != nil {
			c.validateParamListBasic(method.Value.Parameters)
		}
		if method.Kind == "constructor" {
			if method.IsStatic {
				c.addErrorWithCode(method.Key, "TS1089", "'static' modifier cannot appear on a constructor declaration.")
			}
			if method.Value != nil {
				if method.Value.TypeParameters != nil {
					if len(method.Value.TypeParameters) > 0 {
						c.addErrorWithCode(method.Value.TypeParameters[0], errors.TS1092, "Type parameters cannot appear on a constructor declaration.")
					} else {
						c.addErrorWithCode(method.Key, errors.TS1092, "Type parameters cannot appear on a constructor declaration.")
					}
				}
				if method.Value.ReturnTypeAnnotation != nil {
					c.addErrorWithCode(method.Value.ReturnTypeAnnotation, errors.TS1093, "Type annotation cannot appear on a constructor declaration.")
					// Reported; a constructor has no return type to check the body against.
					method.Value.ReturnTypeAnnotation = nil
				}
			}
		} else if method.Kind == "setter" && method.Value != nil {
			// A setter's value parameter takes its type from the getter.
			c.markParametersContextual(method.Value.Parameters, nil)
			for _, param := range method.Value.Parameters {
				if param.Optional {
					c.addErrorWithCode(param.Name, errors.TS1051, "A 'set' accessor cannot have an optional parameter.")
				}
				if param.DefaultValue != nil {
					c.addErrorWithCode(param.Name, errors.TS1052, "A 'set' accessor parameter cannot have an initializer.")
				}
			}
		}
	}
	// Validate constructor signatures (overloads)
	for _, sig := range body.ConstructorSigs {
		for _, param := range sig.Parameters {
			if param.IsPublic || param.IsPrivate || param.IsProtected || param.IsReadonly {
				c.addErrorWithCode(param.Name, errors.TS2369, "A parameter property is only allowed in a constructor implementation.")
			}
			if param.DefaultValue != nil {
				c.addErrorWithCode(param.Name, errors.TS2371, "A parameter initializer is only allowed in a function or constructor implementation.")
			}
		}
		c.validateParamListBasic(sig.Parameters)
	}
	// Validate method signatures (overloads)
	for _, sig := range body.MethodSigs {
		for _, param := range sig.Parameters {
			if param.DefaultValue != nil {
				c.addErrorWithCode(param.Name, errors.TS2371, "A parameter initializer is only allowed in a function or constructor implementation.")
			}
		}
		c.validateParamListBasic(sig.Parameters)
	}

	// Validate that overload signatures have matching implementations
	c.validateOverloadImplementations(body)
	c.checkClassOverloadAgreement(body)
}

// checkClassDeclaration handles type checking for class declarations
func (c *Checker) checkClassDeclaration(node *parser.ClassDeclaration) {
	if node.Name != nil {
		c.env.MarkBindingKind(node.Name.Value, BindingClass)
	}
	debugPrintf("// [Checker Class] Checking class declaration '%s'\n", node.Name.Value)
	inheritSetterAnnotations(node.Body)

	// Validate class member constraints before type-building.
	// Skip for declare classes: ambient bodies have signatures without implementations
	// and no bodies — that's their intended form.
	ambient := node.Declare || c.inAmbientNamespace || c.inDeclarationFile()
	savedAmbientClass := c.currentClassAmbient
	c.currentClassAmbient = ambient
	defer func() { c.currentClassAmbient = savedAmbientClass }()
	if !ambient && node.Name != nil && node.Name.Value == "Object" && c.legacyModuleFormat != "" {
		c.addErrorAtStart(node.Name, errors.TS2725, fmt.Sprintf(
			"Class name cannot be 'Object' when targeting ES5 and above with module %s.", c.legacyModuleFormat))
	}
	if !ambient && !c.skipValidation() {
		c.validateClassMemberConstraints(node.Body)
		c.checkSuperBeforeThis(node.SuperClass, node.Body)
		c.checkDerivedConstructorSuperCall(node.SuperClass, node.Body)
		c.checkThisInDecoratedStaticInitializers(node)
	}
	if ambient {
		outerAmbient := c.ambientClassBody
		c.ambientClassBody = node.Body
		defer func() { c.ambientClassBody = outerAmbient }()
	}

	// Handle generic classes
	if len(node.TypeParameters) > 0 {
		c.checkStaticTypeParameterRefs(node.TypeParameters, node.Body)
		c.checkGenericClassDeclaration(node)
		return
	}

	// Track abstract classes for instantiation validation
	if node.IsAbstract {
		c.abstractClasses[node.Name.Value] = true
		debugPrintf("// [Checker Class] Marked class '%s' as abstract\n", node.Name.Value)
	}

	// Note: decorator type checking is deferred to after all declarations
	// are processed (see checkAllDecorators in checker.go)

	// Set up class context for access control checking
	prevContext := c.currentClassContext
	c.setClassContext(node.Name.Value, types.AccessContextExternal)
	defer func() { c.currentClassContext = prevContext }()

	c.declareBlockScoped(c.env, node.Name.Value, node.Name.Token, bsClass)

	// 1. Check if class name is already defined IN THE CURRENT SCOPE ONLY.
	// Using Resolve() would walk up the scope chain and incorrectly flag a class
	// inside a namespace as conflicting with an outer class of the same name.
	if c.env.HasLocalSymbol(node.Name.Value) && !(c.isModule && c.env.shadowBuiltin(node.Name.Value)) {
		c.redeclarationReportedByBinder()
		return
	}

	// 1.5. EARLY DEFINITION: Create a forward reference type and define it early
	// This allows methods to reference the class constructor during processing
	forwardRefType := &types.ForwardReferenceType{
		ClassName:      node.Name.Value,
		TypeParameters: nil, // Non-generic class
	}
	c.env.Define(node.Name.Value, forwardRefType, false)
	debugPrintf("// [Checker Class] Early defined forward reference for non-generic class '%s'\n", node.Name.Value)

	// 2. PRE-REGISTER the class type alias BEFORE processing the body
	// This allows self-referencing return types like `setName(): Person` to resolve
	// Create empty ObjectType first, then populate it during createInstanceType
	placeholderType := types.NewClassInstanceType(node.Name.Value)
	if existing, ok := c.env.ResolveTypeLocal(node.Name.Value); ok {
		if pending, isObj := existing.(*types.ObjectType); isObj && pending.Pending {
			// Fill the Pass 0 placeholder in place: types computed before
			// this declaration (hoisted aliases) hold this very object.
			placeholderType = pending.AsClassInstance(node.Name.Value)
		}
	}
	if c.declaredInterface(node.Name.Value) || !c.env.DefineTypeAlias(node.Name.Value, placeholderType) {
		// An interface of the same name declared first merges with the class:
		// the class members are added to the interface's own type.
		existing, ok := c.env.ResolveTypeLocal(node.Name.Value)
		iface, isObj := existing.(*types.ObjectType)
		if !ok || !isObj || iface.ClassMeta != nil {
			if isPredefinedTypeName(node.Name.Value) {
				c.addErrorWithCode(node.Name, "TS2414", fmt.Sprintf("Class name cannot be '%s'.", node.Name.Value))
			}
			return
		}
		iface.ReleaseThis()
		iface.ClassMeta = placeholderType.ClassMeta
		for memberName := range iface.Props() {
			iface.ClassMeta.AddMember(memberName, types.AccessPublic, false, false)
		}
		placeholderType = iface
	}
	debugPrintf("// [Checker Class] Pre-registered class type alias '%s' for self-reference support\n", node.Name.Value)

	// 3. Handle inheritance relationships and create instance type from methods and properties
	// Note: createInstanceType will populate the same ObjectType reference
	c.classNameNode = node.Name
	instanceType := c.withComputedKeyOwnTypeParams(nil, func() *types.ObjectType {
		return c.createInstanceTypeInPlace(node.Name.Value, node.Body, heritageRef(node.SuperClass, node.SuperTypeArgs), node.Implements, placeholderType)
	})
	placeholderType.Pending = false
	c.deferRelationCheck(func() { c.checkClassHeritageAccessibility(node, instanceType) })
	c.deferRelationCheck(func() { c.checkClassStaticHeritageAccessibility(node, instanceType) })

	if checkerDebug {
		debugPrintf("// [Checker Class] Finalized class type alias '%s': %s\n",
			node.Name.Value, instanceType.String())
	}

	// 4. Create constructor signatures from constructor overloads or implementation
	constructorSigs := c.createConstructorSignatures(node.Body, instanceType, node.SuperClass != nil)
	// Signatures inherited from the base are shared: each class gets its own
	// copies saying whether it is abstract.
	for i, sig := range constructorSigs {
		if sig.IsAbstract != node.IsAbstract {
			cp := *sig
			cp.IsAbstract = node.IsAbstract
			constructorSigs[i] = &cp
		}
	}

	// 5. Create constructor function type (ObjectType with construct signature)
	// This represents the class constructor function, not a separate "class type"
	constructorType := types.NewConstructorType(constructorSigs[0])
	for _, sig := range constructorSigs[1:] {
		constructorType.WithConstructSignature(sig)
	}
	// Class metadata records the static members' access levels.
	constructorType.AsClassConstructor(node.Name.Value)
	constructorType.ClassMeta.ConstructorAccess = c.declaredConstructorAccess(node.Body, instanceType)
	c.recordClassDeclRange(constructorType.ClassMeta, node.Body)

	// 6. Add static members to the constructor type (can now resolve class name in type annotations)
	constructorType = c.addStaticMembers(node.Body, constructorType, instanceType)
	c.deferRelationCheck(func() { c.checkClassIndexConstraints(node.Body, instanceType, constructorType) })
	c.checkClassInitializationOrder(node.Name.Value, node.Body, instanceType)
	c.attachClassMemberDocs(node.Body, instanceType, constructorType)
	instanceType.Doc, constructorType.Doc = node.Doc, node.Doc
	instanceType.DisplayName, constructorType.DisplayName = classDisplayName(node.Name.Value), "typeof "+classDisplayName(node.Name.Value)
	c.inheritStaticMembers(constructorType, instanceType)
	c.noteCycleClassConstructor(instanceType, constructorType, node.Body)

	// A class extending a type parameter T is a `typeof C & T`: its value is
	// also the constructor it was mixed into (tsc's mixin classes).
	var classValue types.Type = constructorType
	if mixin, ok := c.mixinBases[instanceType]; ok {
		classValue = types.NewIntersectionType(constructorType, mixin)
	}

	// 6. Update the constructor function in the environment (replacing forward reference)
	// When we reference "Animal", we get the constructor function, not a separate class type
	if !c.env.Update(node.Name.Value, classValue) {
		c.addError(node.Name, fmt.Sprintf("failed to update class '%s'", node.Name.Value))
		return
	}

	if checkerDebug {
		debugPrintf("// [Checker Class] Successfully defined class '%s' as constructor type: %s\n",
			node.Name.Value, constructorType.String())
	}

	// TS2515: Non-abstract class must implement all abstract members from superclass.
	if !node.IsAbstract && node.SuperClass != nil {
		c.checkAbstractMembersImplemented(node, instanceType)
	}

	// TS2564: Strict property initialization.
	c.checkStrictPropertyInit(node)
}

// checkAbstractMembersImplemented emits TS2515 if a concrete class fails to implement
// abstract members declared in its superclass chain.
func (c *Checker) checkAbstractMembersImplemented(node *parser.ClassDeclaration, instanceType *types.ObjectType) {
	superIdent, ok := node.SuperClass.(*parser.Identifier)
	if !ok {
		return // non-trivial superclass expression, skip
	}
	superName := superIdent.Value
	if !c.abstractClasses[superName] {
		return // superclass is not abstract, nothing to check
	}

	abstractMembers := c.abstractMethods[superName]
	if len(abstractMembers) == 0 {
		return // no abstract methods to check
	}

	// Collect method/property names implemented in this class (non-abstract)
	implemented := make(map[string]bool)
	for _, method := range node.Body.Methods {
		if method.Key != nil && !method.IsAbstract {
			implemented[c.extractPropertyName(method.Key)] = true
		}
	}
	for _, prop := range node.Body.Properties {
		if prop.Key != nil {
			implemented[c.extractPropertyName(prop.Key)] = true
		}
	}

	var missing []string
	for memberName := range abstractMembers {
		if !implemented[memberName] {
			missing = append(missing, memberName)
		}
	}
	sort.Strings(missing)
	switch {
	case len(missing) == 0:
	case len(missing) == 1:
		c.addErrorWithCode(node.Name, errors.TS2515, fmt.Sprintf("Non-abstract class '%s' does not implement inherited abstract member %s from class '%s'.",
			node.Name.Value, missing[0], superName))
	case len(missing) > 5:
		quoted := make([]string, 4)
		for i := 0; i < 4; i++ {
			quoted[i] = "'" + missing[i] + "'"
		}
		c.addErrorWithCode(node.Name, errors.TS2655, fmt.Sprintf("Non-abstract class '%s' is missing implementations for the following members of '%s': %s and %d more.",
			node.Name.Value, superName, strings.Join(quoted, ", "), len(missing)-4))
	default:
		quoted := make([]string, len(missing))
		for i, name := range missing {
			quoted[i] = "'" + name + "'"
		}
		c.addErrorWithCode(node.Name, errors.TS2654, fmt.Sprintf("Non-abstract class '%s' is missing implementations for the following members of '%s': %s.",
			node.Name.Value, superName, strings.Join(quoted, ", ")))
	}
}

// checkGenericClassDeclaration handles generic class declarations
func (c *Checker) checkGenericClassDeclaration(node *parser.ClassDeclaration) {
	defer c.markGenericComplete(node.Name.Value)
	if checkerDebug {
		debugPrintf("// [Checker Class] Processing generic class '%s' with %d type parameters\n",
			node.Name.Value, len(node.TypeParameters))
	}

	// A class merging into an interface declared before it (React's
	// `interface Component<P = {}, S = {}> extends ComponentLifecycle<P, S>`
	// then `class Component<P, S>`) shares the interface's type parameters,
	// with their defaults, and fills its body: both name one type.
	mergeInto := c.mergeableInterface(node)
	if mergeInto != nil {
		defer c.refillInstances(mergeInto)
	}

	// 1. Create and register type parameters before resolving constraints.
	// TypeScript permits later parameters in earlier constraints, e.g. <T extends U, U>.
	typeParams := make([]*types.TypeParameter, len(node.TypeParameters))
	for i, param := range node.TypeParameters {
		if mergeInto != nil {
			typeParams[i] = mergeInto.TypeParameters[i]
		} else {
			typeParams[i] = &types.TypeParameter{
				Name:       param.Name.Value,
				Const:      param.IsConst,
				In:         param.IsIn,
				Out:        param.IsOut,
				Constraint: types.Any,
				Index:      i,
			}
		}
		param.SetComputedType(&types.TypeParameterType{Parameter: typeParams[i]})
	}

	// 2. Create a new environment with type parameters available as TypeParameterType.
	genericEnv := NewEnclosedEnvironment(c.env)
	for _, typeParam := range typeParams {
		if !genericEnv.DefineTypeParameter(typeParam.Name, typeParam) {
			c.redeclarationReportedByBinder()
		}

		paramType := &types.TypeParameterType{
			Parameter: typeParam,
		}
		genericEnv.DefineTypeAlias(typeParam.Name, paramType)
	}

	originalEnv := c.env
	c.env = genericEnv
	for i, param := range node.TypeParameters {
		typeParam := typeParams[i]

		if param.Constraint != nil {
			// The class itself is in scope in its type parameters'
			// constraints (`class C<T extends C<T>>`).
			c.typeRefSelfName = node.Name.Value
			c.checkTypeRefDefined(param.Constraint)
			c.typeRefSelfName = ""
			if constraintType := c.resolveTypeAnnotation(param.Constraint); constraintType != nil {
				typeParam.SetConstraint(constraintType)
			}
		}

		if param.DefaultType != nil {
			if defaultType := c.resolveTypeAnnotation(param.DefaultType); defaultType != nil {
				typeParam.Default = defaultType

				c.deferTypeParamDefaultCheck(param.DefaultType, defaultType, typeParam.Constraint)
			}
		}
	}
	c.env = originalEnv

	// Create a forward reference type for self-references during class processing
	forwardRefType := &types.ForwardReferenceType{
		ClassName:      node.Name.Value,
		TypeParameters: typeParams,
	}

	// EARLY DEFINITION: Define the class name in the OUTER environment first
	// This allows the final update to work correctly
	savedEnv := c.env
	savedEnv.Define(node.Name.Value, forwardRefType, false)
	debugPrintf("// [Checker Class] Early defined forward reference for '%s' in outer environment\n", node.Name.Value)

	// Switch to generic environment
	c.env = genericEnv

	// Also define in the generic environment for method type checking
	genericEnv.Define(node.Name.Value, forwardRefType, false)
	debugPrintf("// [Checker Class] Early defined forward reference for '%s' in generic environment\n", node.Name.Value)

	// Set as current forward reference for self-references during class processing
	savedCurrentGenericClass := c.currentGenericClass
	savedCurrentForwardRef := c.currentForwardRef
	c.currentGenericClass = nil
	c.currentForwardRef = forwardRefType

	// Track abstract classes for instantiation validation (in generic env)
	if node.IsAbstract {
		c.abstractClasses[node.Name.Value] = true
		debugPrintf("// [Checker Class] Marked generic class '%s' as abstract\n", node.Name.Value)
	}

	// 3. Create a placeholder GenericType for the constructor to update the forward reference
	// This allows method bodies to reference the class constructor correctly
	placeholderConstructorType := &types.GenericType{
		Name:           node.Name.Value + "Constructor", // Internal name
		TypeParameters: typeParams,
		Body:           types.Any, // Placeholder, will be updated later
	}

	// 4. EARLY UPDATE: Replace the forward reference in the generic environment
	// This ensures that methods inside the class can access the constructor
	if !genericEnv.Update(node.Name.Value, placeholderConstructorType) {
		debugPrintf("// [Checker Class] Warning: Could not update generic environment for '%s'\n", node.Name.Value)
	} else {
		debugPrintf("// [Checker Class] Early updated generic environment for '%s' with placeholder constructor type\n", node.Name.Value)
	}

	// 5. Create the instance type body with TypeParameterType references
	c.classNameNode = node.Name
	var instanceType *types.ObjectType
	if mergeInto != nil {
		body := mergeInto.Body.(*types.ObjectType).AsClassInstance(node.Name.Value)
		// The interface's members (its own and those it inherits) are public
		// members of the class, as in the non-generic merge.
		for memberName := range body.Props() {
			body.ClassMeta.AddMember(memberName, types.AccessPublic, false, false)
		}
		instanceType = c.withComputedKeyOwnTypeParams(typeParams, func() *types.ObjectType {
			return c.createInstanceTypeInPlace(node.Name.Value, node.Body, heritageRef(node.SuperClass, node.SuperTypeArgs), node.Implements, body)
		})
	} else {
		instanceType = c.withComputedKeyOwnTypeParams(typeParams, func() *types.ObjectType {
			return c.createInstanceType(node.Name.Value, node.Body, heritageRef(node.SuperClass, node.SuperTypeArgs), node.Implements)
		})
	}

	// 6. Create constructor signatures from constructor overloads or implementation
	constructorSigs := c.createConstructorSignatures(node.Body, instanceType, node.SuperClass != nil)
	// Signatures inherited from the base are shared: each class gets its own
	// copies saying whether it is abstract.
	for i, sig := range constructorSigs {
		if sig.IsAbstract != node.IsAbstract {
			cp := *sig
			cp.IsAbstract = node.IsAbstract
			constructorSigs[i] = &cp
		}
	}

	// 7. Create constructor type
	constructorType := types.NewConstructorType(constructorSigs[0])
	for _, sig := range constructorSigs[1:] {
		constructorType.WithConstructSignature(sig)
	}
	// Class metadata records the static members' access levels.
	constructorType.AsClassConstructor(node.Name.Value)
	constructorType.ClassMeta.ConstructorAccess = c.declaredConstructorAccess(node.Body, instanceType)
	c.recordClassDeclRange(constructorType.ClassMeta, node.Body)
	constructorType = c.addStaticMembers(node.Body, constructorType, instanceType)
	c.deferRelationCheck(func() { c.checkClassIndexConstraints(node.Body, instanceType, constructorType) })
	c.checkClassInitializationOrder(node.Name.Value, node.Body, instanceType)
	c.attachClassMemberDocs(node.Body, instanceType, constructorType)
	instanceType.Doc, constructorType.Doc = node.Doc, node.Doc
	instanceType.GenericName = node.Name.Value
	if mergeInto == nil {
		for _, tp := range typeParams {
			instanceType.GenericArgs = append(instanceType.GenericArgs, &types.TypeParameterType{Parameter: tp})
		}
	}
	if len(typeParams) > 0 {
		names := make([]string, len(typeParams))
		for i, tp := range typeParams {
			names[i] = tp.Name
		}
		text := classDisplayName(node.Name.Value) + "<" + strings.Join(names, ", ") + ">"
		for _, meta := range []*types.ClassMetadata{instanceType.ClassMeta, constructorType.ClassMeta} {
			if meta != nil {
				meta.DisplayText = text
			}
		}
	}
	constructorType.DisplayName = "typeof " + classDisplayName(node.Name.Value)
	c.inheritStaticMembers(constructorType, instanceType)
	c.noteCycleClassConstructor(instanceType, constructorType, node.Body)

	// 8. Create the GenericType for the class
	genericClassType := &types.GenericType{
		Name:           node.Name.Value,
		TypeParameters: typeParams,
		Body:           instanceType,
	}
	if mergeInto != nil {
		genericClassType = mergeInto
	}

	// 9. Create the final GenericType for the constructor
	genericConstructorType := &types.GenericType{
		Name:           node.Name.Value + "Constructor", // Internal name
		TypeParameters: typeParams,
		Body:           constructorType,
		InstanceType:   genericClassType,
	}

	c.noteCycleClassGenerics(instanceType, genericClassType, genericConstructorType)

	// 10. UPDATE AGAIN: Replace the placeholder with the real constructor type
	if !genericEnv.Update(node.Name.Value, genericConstructorType) {
		debugPrintf("// [Checker Class] Warning: Could not update generic environment for '%s' with final type\n", node.Name.Value)
	} else {
		debugPrintf("// [Checker Class] Final updated generic environment for '%s' with real constructor type\n", node.Name.Value)
	}

	// TS2564: Strict property initialization. Must run inside genericEnv so that
	// property types referencing type parameters (e.g. `value: T`) can resolve.
	c.checkStrictPropertyInit(node)

	// Restore environment and current state
	c.env = savedEnv
	c.currentGenericClass = savedCurrentGenericClass
	c.currentForwardRef = savedCurrentForwardRef

	// 9. Update in main environment - store the generic constructor type (replacing forward reference)
	if !c.env.Update(node.Name.Value, genericConstructorType) {
		c.addError(node.Name, fmt.Sprintf("failed to update generic class '%s'", node.Name.Value))
		return
	}

	// Also define the class type alias for type annotations
	if !c.env.DefineTypeAlias(node.Name.Value, genericClassType) {
		debugPrintf("// [Checker Class] WARNING: DefineTypeAlias failed for generic class '%s'.\n", node.Name.Value)
	}

	if checkerDebug {
		debugPrintf("// [Checker Class] Successfully defined generic class '%s' with %d type parameters\n",
			node.Name.Value, len(typeParams))
	}
}

// heritageRef is the superclass of `extends a.B<T>` as the generic reference
// it names, or superClass itself when it has no type arguments.
func heritageRef(superClass parser.Expression, typeArgs []parser.Expression) parser.Expression {
	member, ok := superClass.(*parser.MemberExpression)
	if !ok || len(typeArgs) == 0 {
		return superClass
	}
	name, ok := member.Property.(*parser.Identifier)
	if !ok {
		return superClass
	}
	return &parser.GenericTypeRef{Token: name.Token, Name: name, TypeArguments: typeArgs, Qualifier: member.Object}
}

// mergeableInterface is the generic interface declared before a generic
// class of the same name in the same scope, with the same type parameter
// names, which the class merges into; nil if there is none.
func (c *Checker) mergeableInterface(node *parser.ClassDeclaration) *types.GenericType {
	existing, ok := c.env.ResolveTypeLocal(node.Name.Value)
	if !ok {
		return nil
	}
	// A declaration may leave out trailing type parameters that have defaults
	// (React's class Component<P, S> merges with interface Component<P, S, SS = any>).
	g, ok := existing.(*types.GenericType)
	if !ok || g.InstanceType != nil || len(g.TypeParameters) < len(node.TypeParameters) {
		return nil
	}
	for _, extra := range g.TypeParameters[len(node.TypeParameters):] {
		if extra.Default == nil {
			return nil
		}
	}
	body, ok := g.Body.(*types.ObjectType)
	if !ok || body.ClassMeta != nil {
		return nil
	}
	for i, param := range node.TypeParameters {
		if g.TypeParameters[i].Name != param.Name.Value {
			return nil
		}
	}
	return g
}

// createInstanceType builds an object type representing instances of the class
func (c *Checker) createInstanceType(className string, body *parser.ClassBody, superClass parser.Expression, implements []*parser.Identifier) *types.ObjectType {
	// Create class instance type with metadata
	instanceType := types.NewClassInstanceType(className)
	return c.createInstanceTypeInPlace(className, body, superClass, implements, instanceType)
}

// createInstanceTypeInPlace populates an existing ObjectType with class members
// This allows pre-registering the type for self-referencing return types
func (c *Checker) createInstanceTypeInPlace(className string, body *parser.ClassBody, superClass parser.Expression, implements []*parser.Identifier, instanceType *types.ObjectType) *types.ObjectType {
	// Set current instance type for use in method type inference
	prevInstanceType := c.currentClassInstanceType
	c.currentClassInstanceType = instanceType
	defer func() { c.currentClassInstanceType = prevInstanceType }()
	c.recordInstanceDeclSite(instanceType.ClassMeta, body)
	c.noteClassExtent(body, instanceType)

	// Handle inheritance relationships
	if superClass != nil {
		if instanceType.ClassMeta != nil {
			instanceType.ClassMeta.HasExtendsClause = true
			_, instanceType.ClassMeta.ExtendsNull = superClass.(*parser.NullLiteral)
		}
		c.handleClassInheritance(instanceType, superClass)
	}

	// Handle interface implementations (registration only, validation deferred)
	classNameNode := c.classNameNode
	var interfaceNames []string
	for _, iface := range implements {
		interfaceNames = append(interfaceNames, iface.Value)
		c.registerInterfaceImplementation(instanceType, iface.Value)
	}

	// Collect getters and setters to handle them specially
	getters := make(map[string]*parser.MethodDefinition)
	setters := make(map[string]*parser.MethodDefinition)

	// A member key's `this` is the member's own class (see
	// deferredComputedKeyCheck); the entries added here are tagged with it
	// once the class is built.
	firstKeyCheck := len(c.deferredComputedKeyChecks)
	defer func() {
		for i := firstKeyCheck; i < len(c.deferredComputedKeyChecks); i++ {
			if c.deferredComputedKeyChecks[i].className == "" {
				c.deferredComputedKeyChecks[i].className = className
				c.deferredComputedKeyChecks[i].instanceThis = instanceType
			}
		}
	}()

	// Static members' computed keys are checked like instance ones.
	deferStaticKey := func(key parser.Expression) {
		if computedKey, isComputed := key.(*parser.ComputedPropertyName); isComputed {
			c.deferredComputedKeyChecks = append(c.deferredComputedKeyChecks, deferredComputedKeyCheck{ownTypeParams: c.computedKeyOwnTypeParams, expr: computedKey.Expr, env: c.env, classCtx: c.computedKeyClassContext(className), static: true})
		}
	}
	for _, method := range body.Methods {
		if method.IsStatic {
			deferStaticKey(method.Key)
			// TS2378, as for instance getters below.
			if method.Kind == "getter" && method.Value != nil && method.Value.Body != nil && !bodyContainsReturn(method.Value.Body) && c.endReachable(method.Value.Body) {
				c.addErrorWithCode(method.Key, errors.TS2378, "A 'get' accessor must return a value.")
			}
		}
	}
	for _, sig := range body.MethodSigs {
		if sig.IsStatic {
			deferStaticKey(sig.Key)
		}
	}
	for _, prop := range body.Properties {
		if prop.IsStatic {
			if computedKey, isComputed := prop.Key.(*parser.ComputedPropertyName); isComputed {
				c.deferredComputedKeyChecks = append(c.deferredComputedKeyChecks, deferredComputedKeyCheck{ownTypeParams: c.computedKeyOwnTypeParams, expr: computedKey.Expr, env: c.env, classCtx: c.computedKeyClassContext(className), propertyKey: computedKey, static: true, typeOnlyOK: prop.IsDeclare || prop.IsAbstract || c.currentClassAmbient})
			}
		}
	}

	// First pass: collect getters and setters (also visit computed keys)
	for _, method := range body.Methods {
		if method.Kind == "getter" && !method.IsStatic {
			if computedKey, isComputed := method.Key.(*parser.ComputedPropertyName); isComputed {
				c.deferredComputedKeyChecks = append(c.deferredComputedKeyChecks, deferredComputedKeyCheck{ownTypeParams: c.computedKeyOwnTypeParams, expr: computedKey.Expr, env: c.env, classCtx: c.computedKeyClassContext(className)})
			}
			getters[c.extractPropertyName(method.Key)] = method
		} else if method.Kind == "setter" && !method.IsStatic {
			if computedKey, isComputed := method.Key.(*parser.ComputedPropertyName); isComputed {
				c.deferredComputedKeyChecks = append(c.deferredComputedKeyChecks, deferredComputedKeyCheck{ownTypeParams: c.computedKeyOwnTypeParams, expr: computedKey.Expr, env: c.env, classCtx: c.computedKeyClassContext(className)})
			}
			setters[c.extractPropertyName(method.Key)] = method
		}
	}

	// Second pass: handle getters and setters to create properties
	propertyNames := make(map[string]bool)
	for name := range getters {
		propertyNames[name] = true
	}
	for name := range setters {
		propertyNames[name] = true
	}

	for propName := range propertyNames {
		getter := getters[propName]
		setter := setters[propName]

		var propType types.Type
		var accessLevel types.AccessModifier

		// Determine property type and access level
		if getter != nil {
			c.setClassContext(className, types.AccessContextInstanceMethod)

			c.validateOverrideMethod(getter, superClass, className)

			// TS2378: A 'get' accessor must return a value.
			if getter.Value != nil && getter.Value.Body != nil && !bodyContainsReturn(getter.Value.Body) && c.endReachable(getter.Value.Body) {
				c.addErrorWithCode(getter.Key, errors.TS2378, "A 'get' accessor must return a value.")
			}

			methodType := c.inferMethodType(getter)
			if objType, ok := methodType.(*types.ObjectType); ok && len(objType.CallSigs()) > 0 {
				propType = objType.CallSigs()[0].ReturnType
			}
			accessLevel = c.getAccessLevel(getter.IsPublic, getter.IsPrivate, getter.IsProtected)
			if checkerDebug {
				debugPrintf("// [Checker Class] Found getter for property '%s': %s (%s)\n",
					propName, propType.String(), accessLevel.String())
			}
		}

		accessorSetterLevel := accessLevel
		var writeType types.Type
		if setter != nil {
			c.setClassContext(className, types.AccessContextInstanceMethod)

			c.validateOverrideMethod(setter, superClass, className)

			methodType := c.inferMethodType(setter)
			if setter.Value != nil {
				writeType = setterTakes(methodType, setter.Value.Parameters)
			}
			if objType, ok := methodType.(*types.ObjectType); ok && len(objType.CallSigs()) > 0 {
				sig := objType.CallSigs()[0]
				if len(sig.ParameterTypes) > 0 {
					setterType := sig.ParameterTypes[0]
					if propType == nil {
						propType = setterType
					}
					setterAccessLevel := c.getAccessLevel(setter.IsPublic, setter.IsPrivate, setter.IsProtected)
					if getter == nil {
						accessLevel = setterAccessLevel
					}
					accessorSetterLevel = setterAccessLevel
					if checkerDebug {
						debugPrintf("// [Checker Class] Found setter for property '%s': %s (%s)\n",
							propName, setterType.String(), setterAccessLevel.String())
					}
				}
			}
		}

		if propType != nil {
			// Add the property to the type
			instanceType.SetProperty(propName, propType)
			c.setAccessorWriteType(instanceType, propName, writeType)

			// Add specific getter/setter metadata
			if instanceType.ClassMeta != nil {
				if getter != nil && setter != nil {
					// Reads go through the getter's accessibility, writes
					// through the setter's.
					instanceType.ClassMeta.AddGetterMember(propName, accessLevel, false)
					instanceType.ClassMeta.AddSetterMember(propName, accessorSetterLevel, false)
				} else if getter != nil {
					// Only getter: a read-only property.
					instanceType.ClassMeta.AddGetterMember(propName, accessLevel, false)
					setReadonlyProperty(instanceType, propName, true)
				} else if setter != nil {
					// Only setter
					instanceType.ClassMeta.AddSetterMember(propName, accessLevel, false)
				}
			}

			if checkerDebug {
				debugPrintf("// [Checker Class] Added getter/setter property '%s' to instance type: %s (%s)\n",
					propName, propType.String(), accessLevel.String())
			}
		}
	}

	// Add regular methods to instance type (excluding constructor, static methods, getters, and setters)
	for _, method := range body.Methods {
		if method.Kind != "constructor" && !method.IsStatic && method.Kind != "getter" && method.Kind != "setter" {
			// Set method context for access control checking
			c.setClassContext(className, types.AccessContextInstanceMethod)

			c.validateOverrideMethod(method, superClass, className)

			methodType := c.methodTypeWithOverloads(body, method, c.inferMethodType(method))

			// Determine access level
			accessLevel := c.getAccessLevel(method.IsPublic, method.IsPrivate, method.IsProtected)

			// Check if this is a computed property
			if computedKey, isComputed := method.Key.(*parser.ComputedPropertyName); isComputed {
				c.deferredComputedKeyChecks = append(c.deferredComputedKeyChecks, deferredComputedKeyCheck{ownTypeParams: c.computedKeyOwnTypeParams, expr: computedKey.Expr, env: c.env, classCtx: c.computedKeyClassContext(className)})
				// Try to extract constant property name
				if constantName, isConstant := c.tryExtractConstantComputedPropertyName(computedKey.Expr); isConstant {
					// This is a constant computed property like [Symbol.iterator] - add as specific method
					instanceType.WithClassMethod(constantName, methodType, accessLevel, false, false)
					if checkerDebug {
						debugPrintf("// [Checker Class] Added constant computed method '%s' to instance type: %s (%s)\n",
							constantName, methodType.String(), accessLevel.String())
					}
				}
				// A dynamic computed name adds no member and no index signature.
			} else {
				// Add method with access control metadata
				methodName := c.extractPropertyName(method.Key)
				instanceType.WithClassMethod(methodName, methodType, accessLevel, false, false)

				if checkerDebug {
					debugPrintf("// [Checker Class] Added method '%s' to instance type: %s (%s)\n",
						methodName, methodType.String(), accessLevel.String())
				}
			}
		}
	}

	// Process method signatures (overloads and abstract methods)
	for _, methodSig := range body.MethodSigs {
		if !methodSig.IsStatic {
			if computedKey, isComputed := methodSig.Key.(*parser.ComputedPropertyName); isComputed {
				c.deferredComputedKeyChecks = append(c.deferredComputedKeyChecks, deferredComputedKeyCheck{ownTypeParams: c.computedKeyOwnTypeParams, expr: computedKey.Expr, env: c.env, classCtx: c.computedKeyClassContext(className), typeOnlyOK: methodSig.IsAbstract || c.currentClassAmbient})
			}
			methodName := c.extractPropertyName(methodSig.Key)
			c.setClassContext(className, types.AccessContextInstanceMethod)

			c.validateOverrideMethodSignature(methodSig, superClass, className)

			// Validate the signature types
			c.validateMethodSignature(methodSig)

			// Abstract and optional method signatures contribute members without
			// requiring an implementation in the declaring class.
			if isAccessorSignature(methodSig) {
				if methodSig.IsAbstract {
					if c.abstractMethods[className] == nil {
						c.abstractMethods[className] = make(map[string]bool)
					}
					c.abstractMethods[className][methodName] = true
				}
			} else if methodSig.IsAbstract || methodSig.Optional {
				methodType := c.inferMethodTypeFromSignature(methodSig)
				if methodSig.Optional {
					methodType = types.NewUnionType(methodType, types.Undefined)
				}
				accessLevel := c.getAccessLevel(methodSig.IsPublic, methodSig.IsPrivate, methodSig.IsProtected)

				instanceType.WithClassMethod(methodName, methodType, accessLevel, false, false)
				if checkerDebug {
					debugPrintf("// [Checker Class] Added method signature '%s' to instance type: %s\n", methodName, methodType.String())
				}

				// Track abstract method for subclass implementation checking
				if methodSig.IsAbstract && c.abstractMethods[className] == nil {
					c.abstractMethods[className] = make(map[string]bool)
				}
				if methodSig.IsAbstract {
					c.abstractMethods[className][methodName] = true
				}
			}

			debugPrintf("// [Checker Class] Processed method signature '%s'\n", methodName)
		}
	}

	c.addAccessorSignatures(body, false, instanceType)
	c.addAmbientMethodSignatures(body, false, instanceType)

	// ADDED: Synthesize parameter properties from constructor before processing regular properties
	c.synthesizeParameterProperties(body)

	// Add properties to instance type (excluding static properties)
	for _, prop := range body.Properties {
		if !prop.IsStatic {
			c.validateOverrideProperty(prop, className, instanceType)
			propType := c.inferPropertyType(prop)

			// Determine access level
			accessLevel := c.getAccessLevel(prop.IsPublic, prop.IsPrivate, prop.IsProtected)

			// Check if this is a computed property
			if computedKey, isComputed := prop.Key.(*parser.ComputedPropertyName); isComputed {
				c.deferredComputedKeyChecks = append(c.deferredComputedKeyChecks, deferredComputedKeyCheck{ownTypeParams: c.computedKeyOwnTypeParams, expr: computedKey.Expr, env: c.env, classCtx: c.computedKeyClassContext(className), propertyKey: computedKey, typeOnlyOK: prop.IsDeclare || prop.IsAbstract || c.currentClassAmbient})
				// Try to extract constant property name
				if constantName, isConstant := c.tryExtractConstantComputedPropertyName(computedKey.Expr); isConstant {
					// This is a constant computed property like [Symbol.iterator] - add as specific property
					instanceType.WithClassMember(constantName, propType, accessLevel, false, false)
					if checkerDebug {
						debugPrintf("// [Checker Class] Added constant computed property '%s' to instance type: %s (%s)\n",
							constantName, propType.String(), accessLevel.String())
					}
				}
				// A dynamic computed name adds no member and no index signature.
			} else {
				// Add property with access control metadata
				propName := c.extractPropertyName(prop.Key)
				instanceType.WithClassMember(propName, propType, accessLevel, false, prop.Readonly)
				if _, isString := prop.Key.(*parser.StringLiteral); isString {
					instanceType.NoteStringKey(propName)
				}
				if info := instanceType.GetMemberAccessInfo(propName); info != nil && !prop.IsAccessor && !c.parameterProperties[prop] {
					info.IsField = true
				}

				// Handle optional properties for class instance type
				if prop.Optional {
					instanceType.OptionalProps()[propName] = true
				}

				if checkerDebug {
					debugPrintf("// [Checker Class] Added property '%s' to instance type: %s (%s, readonly: %v, optional: %v)\n",
						propName, propType.String(), accessLevel.String(), prop.Readonly, prop.Optional)
				}
			}
		}
	}

	c.orderInstanceMembersBySource(instanceType, body)
	c.addClassIndexSignatures(body, instanceType, false)

	// FINAL PASS: Check method bodies now that all properties and methods are in the instance type
	// Note: This may report errors for forward references to variables declared after the class.
	// TypeScript allows these at runtime since variables are only accessed when methods are called.
	if c.deferMethodBodies {
		// Defer method body checking until after function hoisting (Pass 2)
		// This ensures hoisted functions (including type predicate functions) are available
		// Save the current environment so type parameters and class context are preserved
		c.deferredMethodBodies = append(c.deferredMethodBodies, deferredMethodBodyCheck{
			classContext: c.currentClassContext,
			className:    className,
			body:         body,
			instanceType: instanceType,
			env:          c.env,
			strict:       c.blockDepth == 0 && c.functionNestingDepth == 0,
		})
		debugPrintf("// [Checker Class] Deferred method body checking for class '%s'\n", className)
	} else {
		c.checkMethodBodiesInInstance(className, body, instanceType)
	}

	// Members must be assignable to the same members of the base class (TS2416).
	c.recordClassMemberKinds(body, instanceType)
	c.deferRelationCheck(func() {
		c.checkClassMembersAgainstBase(className, body, instanceType)
		c.checkClassIndexAgainstBase(classNameNode, body, instanceType)
		c.checkMemberKindOverrides(className, instanceType)
		for _, interfaceName := range interfaceNames {
			c.checkImplementsClause(body, instanceType, interfaceName, classNameNode)
		}
	})

	return instanceType
}

// checkMethodBodiesInInstance performs a final pass to check all method bodies
// after the complete instance type (with all properties) has been built
func (c *Checker) checkMethodBodiesInInstance(className string, body *parser.ClassBody, instanceType *types.ObjectType) {
	c.resolveTypeofInMembers(instanceType)

	// Set up context for method body checking
	prevInstanceType := c.currentClassInstanceType
	c.currentClassInstanceType = instanceType
	defer func() { c.currentClassInstanceType = prevInstanceType }()

	// Set current this type to the instance type
	prevThisType := c.currentThisType
	c.currentThisType = instanceType
	defer func() { c.currentThisType = prevThisType }()

	// Save and restore class context so it doesn't leak after deferred checks
	prevClassContext := c.currentClassContext
	defer func() { c.currentClassContext = prevClassContext }()

	debugPrintf("// [Checker Class] Final pass: checking method bodies for class '%s'\n", className)

	// Check all method bodies (including constructors, but excluding static and generic methods)
	for _, method := range body.Methods {
		if !method.IsStatic && method.Value != nil {
			// Generic methods were already checked when their signature was
			// built, unless that check was deferred to here.
			if len(method.Value.TypeParameters) > 0 && !c.speculatedGenericMethods[method.Value] {
				continue
			}
			delete(c.speculatedGenericMethods, method.Value)

			methodName := c.extractPropertyName(method.Key)
			debugPrintf("// [Checker Class] Checking method body for '%s'\n", methodName)

			// Set appropriate context based on method kind
			savedCtorDepth := c.ctorFunctionDepth
			if method.Kind == "constructor" {
				c.setClassContext(className, types.AccessContextConstructor)
				// The constructor's own body is one function deeper.
				c.ctorFunctionDepth = c.functionNestingDepth + 1
			} else {
				c.setClassContext(className, types.AccessContextInstanceMethod)
			}

			// Check the method body - but preserve the context established here
			c.checkMethodBodyWithContext(method.Value)
			c.ctorFunctionDepth = savedCtorDepth
			c.refineMethodReturnType(instanceType, body, method)
		}
	}

	// Instance property initializers were checked with `this` as any while
	// the instance type was being assembled. Those that read `this` are
	// checked again against the instance; diagnostics already reported are
	// not repeated. A class inside another class's instance initializer
	// may extend a class whose instance type is still incomplete, so it is
	// left alone.
	if c.deferredContextDepth > 0 || c.classBodiesInInstanceInit[body] {
		return
	}
	c.setClassContext(className, types.AccessContextInstanceMethod)
	for _, prop := range body.Properties {
		late := c.lateInitializers[prop]
		if prop == nil || prop.IsStatic || prop.Value == nil || !late && !readsThis(prop.Value) {
			continue
		}
		c.deferredContextDepth++
		if prop.TypeAnnotation != nil {
			if name, ok := getMethodKeyString(prop.Key); ok {
				if declared := instanceType.Props()[name]; declared != nil {
					c.visitWithContext(prop.Value, &ContextualType{ExpectedType: declared, IsContextual: true})
				}
			}
		} else {
			c.visit(prop.Value)
			if name, ok := getMethodKeyString(prop.Key); ok && late {
				instanceType.SetProperty(name, c.initializedPropertyType(prop))
			}
		}
		c.deferredContextDepth--
	}
}

// readsThis reports whether a node reads `this` outside
// any nested function or class (an arrow function shares it).
func readsThis(e parser.Node) bool {
	found := false
	var walk func(n parser.Node)
	walk = func(n parser.Node) {
		if found || isNilNode(n) {
			return
		}
		switch n.(type) {
		case *parser.ThisExpression:
			found = true
			return
		case *parser.FunctionLiteral, *parser.ShorthandMethod, *parser.MethodDefinition,
			*parser.ClassExpression, *parser.ClassDeclaration:
			return
		}
		forEachChildInScope(n, walk)
	}
	walk(e)
	return found
}

// refineMethodReturnType gives a method without a return type annotation the
// return type its body was found to have. The method's signature is built
// before bodies are checked, with an any return; this is tsc's inferred
// return type for callers checked afterwards.
func (c *Checker) refineMethodReturnType(owner *types.ObjectType, body *parser.ClassBody, method *parser.MethodDefinition) {
	if owner != nil && method != nil && method.Value != nil && method.Kind == "getter" && method.Value.ReturnTypeAnnotation == nil {
		// An accessor property typed any before its getter body was checked
		// takes the getter's inferred return type.
		name, known := getMethodKeyString(method.Key)
		if ck, isComputed := method.Key.(*parser.ComputedPropertyName); !known && isComputed {
			name, known = c.tryExtractConstantComputedPropertyName(ck.Expr)
		}
		if !known {
			return
		}
		// An annotated setter's parameter type is the write type; the
		// property keeps it.
		if owner.Props()[name] != types.Any || hasAnnotatedSetter(body, name, method.IsStatic) {
			return
		}
		if fnType, ok := method.Value.GetComputedType().(*types.ObjectType); ok && len(fnType.CallSigs()) == 1 {
			if inferred := fnType.CallSigs()[0].ReturnType; inferred != nil && inferred != types.Any {
				owner.Props()[name] = inferred
			}
		}
		return
	}
	if owner == nil || method == nil || method.Value == nil || method.Kind != "method" ||
		method.Value.ReturnTypeAnnotation != nil || len(method.Value.TypeParameters) > 0 {
		return
	}
	name, known := getMethodKeyString(method.Key)
	if ck, isComputed := method.Key.(*parser.ComputedPropertyName); !known && isComputed {
		name, known = c.tryExtractConstantComputedPropertyName(ck.Expr)
	}
	if !known {
		return
	}
	for _, m := range body.Methods {
		if m != method && m.IsStatic == method.IsStatic && m.Kind == "method" {
			if other, ok := getMethodKeyString(m.Key); ok && other == name {
				return // overloads or duplicates: leave the declared signatures alone
			}
		}
	}
	fnType, ok := method.Value.GetComputedType().(*types.ObjectType)
	if !ok || len(fnType.CallSigs()) != 1 {
		return
	}
	inferred := fnType.CallSigs()[0].ReturnType
	if inferred == nil || inferred == types.Any {
		return
	}
	// `return this` has the polymorphic this type in tsc: a method whose
	// every return is a bare `this` gets it, as `m(): this` would. Other
	// returns of an instance type of this class or a base would be wrong in
	// subclasses, so such methods keep the any return.
	propType, ok := owner.Props()[name].(*types.ObjectType)
	if !ok || len(propType.CallSigs()) != 1 || propType == fnType {
		return
	}
	if method.Value.Body != nil && !method.Value.IsGenerator && !method.Value.IsAsync && returnsOnlyThis(method.Value.Body) {
		if sig := propType.CallSigs()[0]; sig.ReturnType == types.Any {
			sig.ReturnType = &types.TypeParameterType{Parameter: types.PolymorphicThis}
		}
		return
	}
	members := []types.Type{inferred}
	if u, ok := inferred.(*types.UnionType); ok {
		members = u.Types
	}
	for _, m := range members {
		if mo, ok := m.(*types.ObjectType); ok && mo.IsClassInstance() && (mo == owner || c.rel.IsAssignable(owner, mo)) {
			return
		}
	}
	if sig := propType.CallSigs()[0]; sig.ReturnType == types.Any {
		sig.ReturnType = inferred
	}
}

// returnsOnlyThis reports whether a function body returns, and only ever
// returns, a bare `this` (nested functions and classes are not entered).
func returnsOnlyThis(body *parser.BlockStatement) bool {
	sawReturn, onlyThis := false, true
	var walk func(n parser.Node)
	walk = func(n parser.Node) {
		if !onlyThis {
			return
		}
		switch x := n.(type) {
		case *parser.FunctionLiteral, *parser.ArrowFunctionLiteral, *parser.ClassExpression, *parser.ClassDeclaration:
			return
		case *parser.ReturnStatement:
			if _, isThis := x.ReturnValue.(*parser.ThisExpression); !isThis {
				onlyThis = false
			}
			sawReturn = true
			return
		}
		forEachChildInScope(n, walk)
	}
	walk(body)
	return sawReturn && onlyThis
}

// checkMethodBodyWithContext checks a method body while preserving class context
func (c *Checker) checkMethodBodyWithContext(fn *parser.FunctionLiteral) {
	// Save current context
	savedClassContext := c.currentClassContext
	savedThisType := c.currentThisType
	savedInstanceType := c.currentClassInstanceType
	savedEnv := c.env
	savedAllowForwardReferences := c.allowForwardReferences

	// Enable lenient mode for forward references in method bodies
	// This allows methods to reference variables declared after the class
	// (except for top-level classes checked after Pass 2, where every top-level
	// binding is already hoisted and a missing name is a genuine TS2304).
	strictTop := c.strictDeferredMethodBodies
	c.strictDeferredMethodBodies = false
	defer func() { c.strictDeferredMethodBodies = strictTop }()
	c.allowForwardReferences = !strictTop

	// Create a new environment scope for the method body
	c.env = NewEnclosedEnvironment(c.env)

	// Restore class context (it should already be set from the calling context)
	c.currentClassContext = savedClassContext
	c.currentThisType = savedThisType
	c.currentClassInstanceType = savedInstanceType

	// Set up 'super' in the environment if the class has a parent
	if savedInstanceType != nil && savedInstanceType.ClassMeta != nil && savedInstanceType.ClassMeta.SuperClassName != "" {
		// For constructor context, super should be the parent constructor
		// For method context, super should be the parent instance
		if savedClassContext != nil && (savedClassContext.ContextType == types.AccessContextConstructor || savedClassContext.ContextType == types.AccessContextStaticMethod) {
			// Get the parent constructor
			if superConstructor, _, exists := c.env.Resolve(savedInstanceType.ClassMeta.SuperClassName); exists {
				c.env.Define("super", superConstructor, true)
			}
		} else {
			// Get the parent instance type
			if superInstanceType := c.getClassInstanceType(savedInstanceType.ClassMeta.SuperClassName); superInstanceType != nil {
				c.env.Define("super", superInstanceType, true)
			}
		}
	}

	defer func() {
		// Restore environment and context after checking
		c.env = savedEnv
		c.currentClassContext = savedClassContext
		c.currentThisType = savedThisType
		c.currentClassInstanceType = savedInstanceType
		c.allowForwardReferences = savedAllowForwardReferences
	}()

	// Check the function literal
	c.markVoidOnly(fn)
	c.pushMemberFrame(savedClassContext, savedThisType, savedInstanceType)
	defer c.popMemberFrame()
	c.checkFunctionLiteral(fn)
}

// validateOverrideMethod validates the usage of the override keyword
func (c *Checker) validateOverrideMethod(method *parser.MethodDefinition, superClass parser.Expression, className string) {
	methodName := c.extractPropertyName(method.Key)
	c.validateClassMemberOverride(method.Key, methodName, method.IsStatic, method.IsOverride, false, className, c.currentClassInstanceType)
	debugPrintf("// [Checker Class] Override validation for method '%s' in class '%s'\n", methodName, className)
}

// inferMethodTypeFromSignature creates a function type from a method signature (for abstract methods)
func (c *Checker) inferMethodTypeFromSignature(methodSig *parser.MethodSignature) types.Type {
	ctx := &FunctionCheckContext{
		FunctionName:         c.extractPropertyName(methodSig.Key),
		TypeParameters:       methodSig.TypeParameters,
		Parameters:           methodSig.Parameters,
		RestParameter:        methodSig.RestParameter,
		ReturnTypeAnnotation: methodSig.ReturnTypeAnnotation,
		Body:                 nil,
	}
	signature, _, _, _, _, _ := c.resolveFunctionParameters(ctx)
	if signature == nil {
		return types.Any
	}
	if signature.ReturnType == nil {
		signature.ReturnType = types.Void
	}

	return types.NewFunctionType(signature)
}

// methodTypeWithOverloads returns the type callers see for a method. When the
// method has overload signatures, those are its call signatures and the
// implementation signature is not callable from outside; otherwise implType.
func (c *Checker) methodTypeWithOverloads(body *parser.ClassBody, method *parser.MethodDefinition, implType types.Type) types.Type {
	name, known := getMethodKeyString(method.Key)
	if !known {
		return implType
	}
	var sigs []*types.Signature
	for _, sig := range body.MethodSigs {
		if sig.IsAbstract || sig.Optional || sig.IsStatic != method.IsStatic || sig.Key == nil {
			continue
		}
		if sigName, ok := getMethodKeyString(sig.Key); !ok || sigName != name {
			continue
		}
		if obj, ok := c.inferMethodTypeFromSignature(sig).(*types.ObjectType); ok {
			sigs = append(sigs, obj.CallSigs()...)
		}
	}
	if len(sigs) == 0 {
		return implType
	}
	result := types.NewObjectType()
	result.Materialize()
	result.CallSignatures = sigs
	return result
}

// validateOverrideMethodSignature validates the usage of the override keyword for method signatures
func (c *Checker) validateOverrideMethodSignature(methodSig *parser.MethodSignature, superClass parser.Expression, className string) {
	methodName := c.extractPropertyName(methodSig.Key)
	c.validateClassMemberOverride(methodSig.Key, methodName, methodSig.IsStatic, methodSig.IsOverride, methodSig.IsAbstract, className, c.currentClassInstanceType)
	debugPrintf("// [Checker Class] Override validation for method signature '%s' in class '%s'\n", methodName, className)
}

func (c *Checker) validateOverrideProperty(prop *parser.PropertyDefinition, className string, instanceType *types.ObjectType) {
	if prop.IsDeclare && !prop.IsOverride {
		return
	}
	propName := c.extractPropertyName(prop.Key)
	c.overrideParamProperty = c.parameterProperties[prop]
	c.validateClassMemberOverride(prop.Key, propName, prop.IsStatic, prop.IsOverride, false, className, instanceType)
	c.overrideParamProperty = false
	debugPrintf("// [Checker Class] Override validation for property '%s' in class '%s'\n", propName, className)
}

// validateClassMemberOverride checks a member's `override` modifier, once the
// class's base is known: a mixin application's may be declared below it.
func (c *Checker) validateClassMemberOverride(node parser.Node, memberName string, isStatic, hasOverride, currentIsAbstract bool, className string, instanceType *types.ObjectType) {
	if hasOverride && c.isNonBindableDynamicName(node) {
		c.addErrorWithCode(node, errors.TS4127, "This member cannot have an 'override' modifier because its name is dynamic.")
		return
	}
	if memberName == "" || instanceType == nil || instanceType.ClassMeta == nil {
		return
	}
	if !hasOverride && !c.noImplicitOverride {
		return
	}
	ambient, paramProperty := c.currentClassAmbient, c.overrideParamProperty
	c.deferRelationCheck(func() {
		c.checkClassMemberOverride(node, memberName, isStatic, hasOverride, currentIsAbstract, ambient, paramProperty, className, instanceType)
	})
}

func (c *Checker) checkClassMemberOverride(node parser.Node, memberName string, isStatic, hasOverride, currentIsAbstract, ambient, paramProperty bool, className string, instanceType *types.ObjectType) {

	if instanceType.ClassMeta.SuperClassName == "" {
		if hasOverride {
			c.addErrorWithCode(node, errors.TS4112, fmt.Sprintf("This member cannot have an 'override' modifier because its containing class '%s' does not extend another class.", className))
		}
		return
	}

	baseName, inherited := c.hasInheritedClassMember(instanceType, memberName, isStatic)
	if hasOverride {
		if !inherited {
			if suggestion := getSpellingSuggestion(memberName, c.inheritedClassMemberNames(instanceType, isStatic)); suggestion != "" {
				c.addErrorWithCode(node, errors.TS4117, fmt.Sprintf("This member cannot have an 'override' modifier because it is not declared in the base class '%s'. Did you mean '%s'?", baseName, suggestion))
			} else {
				c.addErrorWithCode(node, errors.TS4113, fmt.Sprintf("This member cannot have an 'override' modifier because it is not declared in the base class '%s'.", baseName))
			}
		}
		return
	}

	// tsc's checkMemberForOverrideModifier: not in an ambient class; a
	// member implementing an abstract one needs no modifier unless it is
	// abstract itself (TS4116).
	if c.noImplicitOverride && inherited && !ambient {
		if c.inheritedAbstractClassMember(instanceType, memberName, isStatic) {
			if currentIsAbstract {
				c.addErrorWithCode(node, "TS4116", fmt.Sprintf("This member must have an 'override' modifier because it overrides an abstract method that is declared in the base class '%s'.", baseName))
			}
			return
		}
		if paramProperty {
			c.addErrorWithCode(node, "TS4115", fmt.Sprintf("This parameter property must have an 'override' modifier because it overrides a member in base class '%s'.", baseName))
			return
		}
		c.addErrorWithCode(node, errors.TS4114, fmt.Sprintf("This member must have an 'override' modifier because it overrides a member in the base class '%s'.", baseName))
	}
}

func (c *Checker) inheritedAbstractClassMember(instanceType *types.ObjectType, memberName string, isStatic bool) bool {
	if isStatic || instanceType == nil {
		return false
	}

	visited := make(map[*types.ObjectType]bool)
	var visit func(*types.ObjectType) bool
	visit = func(obj *types.ObjectType) bool {
		if obj == nil || visited[obj] {
			return false
		}
		visited[obj] = true

		if obj.ClassMeta != nil {
			if methods := c.abstractMethods[obj.ClassMeta.ClassName]; methods != nil && methods[memberName] {
				return true
			}
		}
		for _, baseType := range obj.Bases() {
			if baseObj, ok := baseType.(*types.ObjectType); ok && visit(baseObj) {
				return true
			}
		}
		return false
	}

	for _, baseType := range instanceType.Bases() {
		if baseObj, ok := baseType.(*types.ObjectType); ok && visit(baseObj) {
			return true
		}
	}
	return false
}

func (c *Checker) hasInheritedClassMember(instanceType *types.ObjectType, memberName string, isStatic bool) (string, bool) {
	if instanceType == nil || instanceType.ClassMeta == nil || instanceType.ClassMeta.SuperClassName == "" {
		return "", false
	}
	baseName := instanceType.ClassMeta.SuperClassName
	visited := make(map[*types.ObjectType]bool)

	if isStatic {
		if baseCtor, ok := instanceType.ClassMeta.SuperConstructorType.(*types.ObjectType); ok {
			return baseName, c.objectTypeHasClassMember(baseCtor, memberName, true, visited)
		}
		return baseName, false
	}

	for _, baseType := range instanceType.Bases() {
		if baseObj, ok := baseType.(*types.ObjectType); ok {
			if c.objectTypeHasClassMember(baseObj, memberName, false, visited) {
				return baseName, true
			}
		}
	}
	return baseName, false
}

func (c *Checker) objectTypeHasClassMember(obj *types.ObjectType, memberName string, isStatic bool, visited map[*types.ObjectType]bool) bool {
	if obj == nil || visited[obj] {
		return false
	}
	visited[obj] = true

	if _, ok := obj.Props()[memberName]; ok {
		return true
	}
	if obj.ClassMeta != nil {
		if info := obj.ClassMeta.GetMemberAccess(memberName); info != nil && info.IsStatic == isStatic {
			return true
		}
	}

	if isStatic {
		if obj.ClassMeta != nil {
			if baseCtor, ok := obj.ClassMeta.SuperConstructorType.(*types.ObjectType); ok {
				if c.objectTypeHasClassMember(baseCtor, memberName, true, visited) {
					return true
				}
			}
		}
		// A constructor's bases are its base class constructors.
		for _, baseType := range obj.Bases() {
			if baseCtor, ok := baseType.(*types.ObjectType); ok && c.objectTypeHasClassMember(baseCtor, memberName, true, visited) {
				return true
			}
		}
		return false
	}

	for _, baseType := range obj.Bases() {
		if baseObj, ok := baseType.(*types.ObjectType); ok {
			if c.objectTypeHasClassMember(baseObj, memberName, false, visited) {
				return true
			}
		}
	}
	return false
}

// createConstructorSignatures creates the externally visible signatures for the class constructor.
// Constructor overload signatures are what callers see; the implementation signature is only used
// when no overload signatures are declared.
func (c *Checker) createConstructorSignatures(body *parser.ClassBody, instanceType *types.ObjectType, isDerived bool) []*types.Signature {
	if len(body.ConstructorSigs) > 0 {
		signatures := make([]*types.Signature, 0, len(body.ConstructorSigs))
		for _, sig := range body.ConstructorSigs {
			signatures = append(signatures, &types.Signature{
				ParameterNames:    parameterNameStrings(sig.Parameters, sig.RestParameter),
				ParameterTypes:    c.extractParameterTypesFromSignature(sig),
				ReturnType:        instanceType,
				OptionalParams:    c.extractOptionalParamsFromSignature(sig),
				IsVariadic:        sig.RestParameter != nil,
				RestParameterType: c.extractRestParameterTypeFromSignature(sig),
			})
		}
		return signatures
	}

	// Find the constructor method implementation first (this is what's used at runtime)
	var constructor *parser.MethodDefinition
	for _, method := range body.Methods {
		if method.Kind == "constructor" {
			constructor = method
			break
		}
	}

	if constructor != nil {
		// Extract parameter types from constructor implementation
		paramTypes := c.extractParameterTypes(constructor.Value)
		optionalParams := c.extractOptionalParams(constructor.Value)
		isVariadic := constructor.Value.RestParameter != nil
		restParamType := c.extractRestParameterType(constructor.Value)

		debugPrintf("// [Checker Class] createConstructorSignature: RestParameter=%v, IsVariadic=%v, RestParamType=%v\n",
			constructor.Value.RestParameter != nil, isVariadic, restParamType)

		return []*types.Signature{{
			ParameterNames:    parameterNameStrings(constructor.Value.Parameters, constructor.Value.RestParameter),
			ParameterTypes:    paramTypes,
			ReturnType:        instanceType,
			OptionalParams:    optionalParams,
			IsVariadic:        isVariadic,
			RestParameterType: restParamType,
		}}
	}

	// Default constructor
	// Base class: constructor() {}
	// Derived class: constructor(...args) { super(...args); }
	if isDerived {
		// The implicit constructor passes its arguments to the base's, so it
		// takes the base's construct signatures.
		if instanceType.ClassMeta != nil {
			if base, ok := c.resolveStructural(instanceType.ClassMeta.SuperConstructorType).(*types.ObjectType); ok && len(base.ConstructSigs()) > 0 {
				var sigs []*types.Signature
				for _, sig := range base.ConstructSigs() {
					if len(sig.TypeParameters) > 0 {
						sigs = nil
						break
					}
					inherited := *sig
					inherited.ReturnType = instanceType
					sigs = append(sigs, &inherited)
				}
				if len(sigs) > 0 {
					return sigs
				}
			}
		}
		// Otherwise the default constructor accepts any arguments
		return []*types.Signature{{
			ParameterNames:    []string{"args"},
			ParameterTypes:    []types.Type{},
			ReturnType:        instanceType,
			OptionalParams:    []bool{},
			IsVariadic:        true,
			RestParameterType: &types.ArrayType{ElementType: types.Any}, // Array of any
		}}
	}

	// Base class default constructor: no parameters
	return []*types.Signature{{
		ParameterTypes:    []types.Type{},
		ReturnType:        instanceType,
		OptionalParams:    []bool{},
		IsVariadic:        false,
		RestParameterType: nil,
	}}
}

// isEmptyFunctionBody checks if a function body is empty (abstract methods)
func (c *Checker) isEmptyFunctionBody(body parser.Node) bool {
	if blockStmt, ok := body.(*parser.BlockStatement); ok {
		return len(blockStmt.Statements) == 0
	}
	return false
}

// inferMethodType determines the type of a class method
func (c *Checker) inferMethodType(method *parser.MethodDefinition) types.Type {

	if method.Value == nil {
		methodName := c.extractPropertyName(method.Key)
		debugPrintf("// [Checker Class] Method '%s' has no function value, using Any\n", methodName)
		return types.Any
	}

	// For generic methods, we need to check them properly to make type parameters available
	if len(method.Value.TypeParameters) > 0 {
		c.markVoidOnly(method.Value)
		// Check the method's function literal which will handle type parameters
		if c.deferMethodBodies {
			// Outer declarations are not hoisted yet, so this pass only
			// supplies the signature; the body is checked for real with the
			// other method bodies (checkMethodBodiesInInstance).
			c.speculate(func() { c.checkFunctionLiteral(method.Value) })
			if c.speculatedGenericMethods == nil {
				c.speculatedGenericMethods = make(map[*parser.FunctionLiteral]bool)
			}
			c.speculatedGenericMethods[method.Value] = true
		} else {
			c.checkFunctionLiteral(method.Value)
		}

		// Get the computed type from the function literal
		if computedType := method.Value.GetComputedType(); computedType != nil {
			return computedType
		}
		// Fallback if checking failed
		return types.Any
	}

	// NOTE: Non-generic method body checking deferred to second pass after properties are added to instance type

	// Extract parameter types and return type from the function
	paramTypes := c.extractParameterTypes(method.Value)
	returnType := c.inferReturnType(method.Value)
	if returnType == types.Any && method.Value.ReturnTypeAnnotation == nil {
		if simpleReturnType := c.inferSimpleMethodReturnType(method.Value); simpleReturnType != nil {
			returnType = simpleReturnType
		}
	}
	optionalParams := c.extractOptionalParams(method.Value)
	isVariadic := method.Value.RestParameter != nil
	restParameterType := c.extractRestParameterType(method.Value)

	signature := &types.Signature{
		ParameterNames:    parameterNameStrings(method.Value.Parameters, method.Value.RestParameter),
		ParameterTypes:    paramTypes,
		ReturnType:        returnType,
		OptionalParams:    optionalParams,
		IsVariadic:        isVariadic,
		RestParameterType: restParameterType,
	}

	return types.NewFunctionType(signature)
}

func (c *Checker) inferSimpleMethodReturnType(fn *parser.FunctionLiteral) types.Type {
	if fn == nil || fn.Body == nil || len(fn.Parameters) > 0 || fn.RestParameter != nil || len(fn.Body.Statements) != 1 {
		return nil
	}
	ret, ok := fn.Body.Statements[0].(*parser.ReturnStatement)
	if !ok || ret.ReturnValue == nil {
		return nil
	}
	if _, ok := ret.ReturnValue.(*parser.ObjectLiteral); !ok {
		return nil
	}
	c.visit(ret.ReturnValue)
	returnType := ret.ReturnValue.GetComputedType()
	if returnType == nil {
		return types.Any
	}
	return c.rel.DeeplyWidenType(returnType)
}

// inferPropertyType determines the type of a class property
func (c *Checker) inferPropertyType(prop *parser.PropertyDefinition) types.Type {
	var propType types.Type

	// First check if there's an explicit type annotation
	if prop.TypeAnnotation != nil {
		annotationType := c.resolveTypeAnnotation(prop.TypeAnnotation)
		if annotationType != nil {
			propType = annotationType
		} else {
			propType = types.Any
		}
		// The initializer of an annotated property is checked against the
		// annotation (reported on the property name, like a variable declaration).
		if prop.Value != nil && annotationType != nil {
			c.visitWithContext(prop.Value, &ContextualType{ExpectedType: annotationType, IsContextual: true})
			if initType := prop.Value.GetComputedType(); initType != nil && !c.assignableToFresh(prop.Value, initType, annotationType) {
				var errNode parser.Node = prop.Value
				if prop.Key != nil {
					errNode = prop.Key
				}
				c.reportNotAssignable(errNode, prop.Value, initType, annotationType, headAssign)
			}
		}
	} else if prop.Value != nil {
		// Type check the initializer expression to get its type. An instance
		// property initializer runs when an instance is created, not when the
		// class is defined; `this` there is the instance, whose type is still
		// being assembled here, so treat it as any.
		if !prop.IsStatic {
			prevThis, prevLater := c.currentThisType, c.usedLaterValue
			c.currentThisType, c.usedLaterValue = types.Any, false
			c.deferredContextDepth++
			c.visit(prop.Value)
			c.deferredContextDepth--
			if c.usedLaterValue {
				if c.lateInitializers == nil {
					c.lateInitializers = map[*parser.PropertyDefinition]bool{}
				}
				c.lateInitializers[prop] = true
			}
			c.currentThisType, c.usedLaterValue = prevThis, prevLater
		} else {
			c.visit(prop.Value)
		}
		propType = c.initializedPropertyType(prop)
	} else {
		// Property without initializer or type annotation gets 'any' type for now
		propType = types.Any
	}

	// A readonly field's type is its plain type: readonly is a property of the
	// member (recorded in ClassMeta), not of the value - `readonly tags:
	// string[]` holds a mutable array.
	return propType
}

// initializedPropertyType is the type a property without an annotation takes
// from its checked initializer. A mutable property takes the widened type
// (`foo = 1` is a number); a readonly one keeps the literal.
func (c *Checker) initializedPropertyType(prop *parser.PropertyDefinition) types.Type {
	initType := prop.Value.GetComputedType()
	if initType == nil {
		return types.Any
	}
	if !prop.Readonly && isWideningInitializer(prop.Value) {
		return c.rel.DeeplyWidenType(initType)
	}
	return c.constLiteralType(prop.Value, initType)
}

// getAccessLevel determines the access level from boolean flags
func (c *Checker) getAccessLevel(isPublic, isPrivate, isProtected bool) types.AccessModifier {
	if isPrivate {
		return types.AccessPrivate
	}
	if isProtected {
		return types.AccessProtected
	}
	// Default to public if no explicit modifier (TypeScript default)
	return types.AccessPublic
}

// addStaticMembers adds static methods and properties to the constructor type.
// instanceType (the class instance type) is provided for setting super context in static field initializers.
func (c *Checker) addStaticMembers(body *parser.ClassBody, constructorType *types.ObjectType, instanceType ...*types.ObjectType) *types.ObjectType {
	// Get the class name from constructor metadata
	className := constructorType.GetClassName()
	c.addAccessorSignatures(body, true, constructorType)
	c.addAmbientMethodSignatures(body, true, constructorType)
	var classInstanceType *types.ObjectType
	if len(instanceType) > 0 {
		classInstanceType = instanceType[0]
	}

	// Static accessors are properties: the getter's return type (else the
	// setter's parameter type), read-only without a setter.
	staticGetters := map[string]types.Type{}
	staticSetters := map[string]types.Type{}
	staticWrites := map[string]types.Type{}
	staticAccess := map[string]types.AccessModifier{}
	for _, method := range body.Methods {
		if !method.IsStatic || (method.Kind != "getter" && method.Kind != "setter") {
			continue
		}
		c.setClassContext(className, types.AccessContextStaticMethod)
		name := c.extractPropertyName(method.Key)
		var accessorType types.Type = types.Any
		if fnType, ok := c.inferMethodType(method).(*types.ObjectType); ok && len(fnType.CallSigs()) > 0 {
			sig := fnType.CallSigs()[0]
			if method.Kind == "setter" && method.Value != nil {
				staticWrites[name] = setterTakes(fnType, method.Value.Parameters)
			}
			if method.Kind == "getter" && sig.ReturnType != nil {
				accessorType = sig.ReturnType
			} else if method.Kind == "setter" && len(sig.ParameterTypes) > 0 {
				accessorType = sig.ParameterTypes[0]
			}
		}
		if method.Kind == "getter" {
			staticGetters[name] = accessorType
		} else {
			staticSetters[name] = accessorType
		}
		if _, seen := staticAccess[name]; !seen || method.Kind == "getter" {
			staticAccess[name] = c.getAccessLevel(method.IsPublic, method.IsPrivate, method.IsProtected)
		}
	}
	for name, t := range staticSetters {
		if _, hasGetter := staticGetters[name]; !hasGetter {
			constructorType.WithClassMember(name, t, staticAccess[name], true, false)
		}
	}
	for name, t := range staticGetters {
		_, hasSetter := staticSetters[name]
		constructorType.WithClassMember(name, t, staticAccess[name], true, !hasSetter)
		c.setAccessorWriteType(constructorType, name, staticWrites[name])
		if !hasSetter {
			setReadonlyProperty(constructorType, name, true)
		}
	}

	// Add static methods
	for _, method := range body.Methods {
		if method.IsStatic && method.Kind != "constructor" && method.Kind != "getter" && method.Kind != "setter" {
			// Set static method context for access control checking
			c.setClassContext(className, types.AccessContextStaticMethod)
			c.validateClassMemberOverride(method.Key, c.extractPropertyName(method.Key), true, method.IsOverride, false, className, classInstanceType)

			methodType := c.methodTypeWithOverloads(body, method, c.inferMethodType(method))

			// Determine access level
			accessLevel := c.getAccessLevel(method.IsPublic, method.IsPrivate, method.IsProtected)

			// Add method with access control metadata
			methodName := c.extractPropertyName(method.Key)
			constructorType.WithClassMethod(methodName, methodType, accessLevel, true, false)

			if checkerDebug {
				debugPrintf("// [Checker Class] Added static method '%s' to constructor type: %s (%s)\n",
					methodName, methodType.String(), accessLevel.String())
			}
		}
	}

	// Add static properties. In static field initializers, `this` refers to the
	// constructor (class object), so set the this type accordingly.
	// Also set class context so `super` resolves correctly.
	prevStaticThisType := c.currentThisType
	c.currentThisType = constructorType
	defer func() { c.currentThisType = prevStaticThisType }()
	c.setClassContext(className, types.AccessContextStaticMethod)
	// Set currentClassInstanceType so super expression check can find the class.
	prevStaticInstanceType := c.currentClassInstanceType
	if classInstanceType != nil {
		c.currentClassInstanceType = classInstanceType
	}
	defer func() { c.currentClassInstanceType = prevStaticInstanceType }()
	for _, prop := range body.Properties {
		if prop.IsStatic {
			c.validateOverrideProperty(prop, className, classInstanceType)
			propType := c.inferPropertyType(prop)

			// Determine access level
			accessLevel := c.getAccessLevel(prop.IsPublic, prop.IsPrivate, prop.IsProtected)

			// Add property with access control metadata
			propName := c.extractPropertyName(prop.Key)
			constructorType.WithClassMember(propName, propType, accessLevel, true, prop.Readonly)

			// Handle optional properties
			if prop.Optional {
				constructorType.OptionalProps()[propName] = true
			}

			if checkerDebug {
				debugPrintf("// [Checker Class] Added static property '%s' to constructor type: %s (%s, readonly: %v)\n",
					propName, propType.String(), accessLevel.String(), prop.Readonly)
			}
		}
	}

	c.addClassIndexSignatures(body, constructorType, true)
	c.deferStaticMethodBodies(className, body, constructorType, classInstanceType)

	return constructorType
}

// deferStaticMethodBodies checks the bodies of static methods and accessors,
// and static blocks, once the constructor type is complete: `this` in them is the class object,
// so it sees the static members and not the instance ones.
func (c *Checker) deferStaticMethodBodies(className string, body *parser.ClassBody, constructorType, instanceType *types.ObjectType) {
	if instanceType != nil && instanceType.GetClassName() != "" {
		className = instanceType.GetClassName() // the constructor type carries no class metadata yet
	}
	var methods []*parser.MethodDefinition
	for _, method := range body.Methods {
		if method.IsStatic && method.Kind != "constructor" && method.Value != nil && len(method.Value.TypeParameters) == 0 {
			methods = append(methods, method)
		}
	}
	if len(methods) == 0 && len(body.StaticInitializers) == 0 {
		return
	}
	strict := c.blockDepth == 0 && c.functionNestingDepth == 0
	run := func() {
		prevThis, prevInstance, prevContext, prevStrict := c.currentThisType, c.currentClassInstanceType, c.currentClassContext, c.strictDeferredMethodBodies
		defer func() {
			c.currentThisType, c.currentClassInstanceType, c.currentClassContext, c.strictDeferredMethodBodies = prevThis, prevInstance, prevContext, prevStrict
		}()
		c.currentThisType = constructorType
		if instanceType != nil {
			c.currentClassInstanceType = instanceType
		}
		c.strictDeferredMethodBodies = strict
		for _, method := range methods {
			c.setClassContext(className, types.AccessContextStaticMethod)
			c.checkMethodBodyWithContext(method.Value)
			c.refineMethodReturnType(constructorType, body, method)
		}
		c.checkStaticBlocks(className, body)
	}
	if c.deferMethodBodies {
		c.deferredMethodBodies = append(c.deferredMethodBodies, deferredMethodBodyCheck{env: c.env, run: run})
		return
	}
	run()
}

// extractParameterTypes extracts types from function parameters
func (c *Checker) extractParameterTypes(fn *parser.FunctionLiteral) []types.Type {
	var paramTypes []types.Type

	// If the function has type parameters, create a temporary environment with them
	originalEnv := c.env
	if len(fn.TypeParameters) > 0 {
		typeParamEnv := NewEnclosedEnvironment(c.env)

		// Define each type parameter in the environment
		for i, typeParamNode := range fn.TypeParameters {
			// Resolve default type if present
			var defaultType types.Type
			if typeParamNode.DefaultType != nil {
				defaultType = c.resolveTypeAnnotation(typeParamNode.DefaultType)
			}

			// Create the type parameter
			typeParam := &types.TypeParameter{
				Name:       typeParamNode.Name.Value,
				Const:      typeParamNode.IsConst,
				In:         typeParamNode.IsIn,
				Out:        typeParamNode.IsOut,
				Constraint: types.Any, // Simple constraint for now
				Default:    defaultType,
				Index:      i,
			}

			// Create a type parameter type
			typeParamType := &types.TypeParameterType{
				Parameter: typeParam,
			}

			// Define in the environment
			typeParamEnv.DefineTypeAlias(typeParam.Name, typeParamType)
		}

		// Use the type param environment for resolving parameter types
		c.env = typeParamEnv
	}

	scope := c.functionSignatureScope(c.env, fn.Parameters, nil, nil)
	for _, param := range fn.Parameters {
		if param.IsThis {
			continue // the receiver is not an argument
		}
		if param.TypeAnnotation != nil {
			// Use explicit type annotation
			paramType := scope.resolve(param.TypeAnnotation)
			scope.defineParam(param, paramType)
			if paramType != nil {
				paramTypes = append(paramTypes, paramType)
			} else {
				paramTypes = append(paramTypes, types.Any)
			}
		} else {
			// No type annotation, use 'any'
			paramTypes = append(paramTypes, types.Any)
		}
	}

	// Restore original environment
	c.env = originalEnv

	return paramTypes
}

// extractOptionalParams determines which parameters are optional
func (c *Checker) extractOptionalParams(fn *parser.FunctionLiteral) []bool {
	flags := c.optionalParamFlags(fn.Parameters, false)
	optionalParams := make([]bool, 0, len(fn.Parameters))
	for i, param := range fn.Parameters {
		if !param.IsThis {
			optionalParams = append(optionalParams, flags[i])
		}
	}

	return optionalParams
}

// extractRestParameterType gets the type of the rest parameter if present
func (c *Checker) extractRestParameterType(fn *parser.FunctionLiteral) types.Type {
	if fn.RestParameter == nil {
		return nil
	}

	if fn.RestParameter.TypeAnnotation != nil {
		// If the function has type parameters, create a temporary environment with them
		originalEnv := c.env
		if len(fn.TypeParameters) > 0 {
			typeParamEnv := NewEnclosedEnvironment(c.env)

			// Define each type parameter in the environment
			for i, typeParamNode := range fn.TypeParameters {
				// Resolve default type if present
				var defaultType types.Type
				if typeParamNode.DefaultType != nil {
					defaultType = c.resolveTypeAnnotation(typeParamNode.DefaultType)
				}

				// Create the type parameter
				typeParam := &types.TypeParameter{
					Name:       typeParamNode.Name.Value,
					Const:      typeParamNode.IsConst,
					In:         typeParamNode.IsIn,
					Out:        typeParamNode.IsOut,
					Constraint: types.Any, // Simple constraint for now
					Default:    defaultType,
					Index:      i,
				}

				// Create a type parameter type
				typeParamType := &types.TypeParameterType{
					Parameter: typeParam,
				}

				// Define in the environment
				typeParamEnv.DefineTypeAlias(typeParam.Name, typeParamType)
			}

			// Use the type param environment for resolving rest parameter type
			c.env = typeParamEnv
		}

		// Use explicit type annotation
		restType := c.definedFunctionScope(fn, fn.RestParameter.TypeAnnotation).resolve(fn.RestParameter.TypeAnnotation)

		// Restore original environment
		c.env = originalEnv

		if restType != nil {
			return restType
		}
	}

	// Default to any[] for rest parameters
	return &types.ArrayType{ElementType: types.Any}
}

// handleClassInheritance processes class inheritance (extends clause)
func (c *Checker) handleClassInheritance(instanceType *types.ObjectType, superClassExpr parser.Expression) {
	if checkerDebug {
		debugPrintf("// [Checker Class] === STARTING handleClassInheritance: %s extends %s ===\n", instanceType.GetClassName(), superClassExpr.String())
	}

	// Handle different superclass types
	var constructorType types.Type
	var superType types.Type
	var exists bool
	dropAnyBase(instanceType)
	if c.deferCycleClassBase(instanceType, superClassExpr) {
		c.extendAny(instanceType, superClassExpr)
		return
	}
	// A base that is in error is not an any base: nothing is inherited.
	errorsBefore := len(c.errors)

	debugPrintf("// [Checker Class] Analyzing superclass expression type: %T\n", superClassExpr)

	// If it's a simple identifier, try to resolve it as a variable (class constructor or function)
	if ident, ok := superClassExpr.(*parser.Identifier); ok {
		debugPrintf("// [Checker Class] Superclass is simple identifier: %s\n", ident.Value)
		constructorType, _, exists = c.env.Resolve(ident.Value)
		if !exists && c.settlePendingClass(ident.Value) {
			if !c.inAmbientNamespace && !c.inDeclarationFile() && c.env.declaresClassAfter(ident) {
				c.addErrorWithCode(ident, tsClassUsedBefore, fmt.Sprintf("Class '%s' used before its declaration.", ident.Value))
			}
			constructorType, _, exists = c.env.Resolve(ident.Value)
			errorsBefore = len(c.errors)
		}
		if !exists {
			// A class/let/const declared later in the file is reported by
			// reportMissingSuperclass (TS2449/TS2448), even though its type
			// may already be registered.
			if c.blockScopedInfoFor(ident.Value) == nil {
				if c.deferMethodBodies && c.programHoistedNames[ident.Value] {
					// Classes are checked before top-level variables and
					// functions are defined, so the name may still appear;
					// decide once every declaration is in place.
					c.deferredHeritageChecks = append(c.deferredHeritageChecks, deferredHeritageCheck{expr: ident, env: c.env, instance: instanceType})
					return
				}
				// tsc: a class's own type parameters are not in scope in its
				// base class expression, so naming one is plain TS2304.
				_, ownTypeParam := c.env.typeParameters[ident.Value]
				if typeOnly, found := c.env.ResolveType(ident.Value); found && !ownTypeParam {
					// A type-only name (interface or alias) used where a value is needed.
					if _, isObj := types.GetEffectiveType(typeOnly).(*types.ObjectType); isObj {
						c.addErrorWithCode(superClassExpr, errors.TS2689, fmt.Sprintf("Cannot extend an interface '%s'. Did you mean 'implements'?", ident.Value))
					} else {
						c.addErrorWithCode(superClassExpr, errors.TS2693, fmt.Sprintf("'%s' only refers to a type, but is being used as a value here.", ident.Value))
					}
					return
				}
			}
			if info := c.blockScopedInfoFor(ident.Value); info != nil && c.deferMethodBodies && (info.ambient ||
				info.kind != bsClass && ident.Token != nil && ident.Token.StartPos >= info.pos) {
				// A let/const above the class, or a `declare class` anywhere,
				// defined by a later pass:
				// its base is wired once it is (wireDeferredClassBases).
				c.deferredHeritageChecks = append(c.deferredHeritageChecks, deferredHeritageCheck{expr: ident, env: c.env, instance: instanceType, wireOnly: true})
			}
			c.reportMissingSuperclass(ident)
			// Carry on with an any-typed base so later uses of the class resolve.
			constructorType, exists = types.Any, true
		}
		// For identifiers, the constructor type is also the super type
		superType = constructorType
	} else if genRef, ok := superClassExpr.(*parser.GenericTypeRef); ok {
		// For generic type applications like Container<T>, we need to:
		// 1. Resolve the base type as a constructor
		// 2. Instantiate it with the given type arguments
		debugPrintf("// [Checker Class] Processing GenericTypeRef for '%s'\n", genRef.Name.Value)
		debugPrintf("// [Checker Class] Looking for generic base constructor '%s'\n", genRef.Name.Value)
		var baseConstructor types.Type
		var resolveExists bool
		if genRef.Qualifier != nil {
			// `extends React.Component<P>`: the constructor is the qualified
			// value.
			if c.settleQualifiedBase(genRef.Qualifier, genRef.Name) {
				c.basesInProgress = append(c.basesInProgress, deferredHeritageCheck{env: c.env, instance: instanceType, base: superClassExpr})
				return
			}
			errorsBefore = len(c.errors)
			member := &parser.MemberExpression{Token: genRef.Token, Object: genRef.Qualifier, Property: genRef.Name}
			savedAllowForwardReferences := c.allowForwardReferences
			c.allowForwardReferences = true
			c.visit(member)
			c.allowForwardReferences = savedAllowForwardReferences
			baseConstructor = member.GetComputedType()
			resolveExists = baseConstructor != nil
		} else {
			baseConstructor, _, resolveExists = c.env.Resolve(genRef.Name.Value)
		}
		if !resolveExists {
			debugPrintf("// [Checker Class] Generic base constructor '%s' not found in environment\n", genRef.Name.Value)
			if _, isType := c.env.ResolveType(genRef.Name.Value); isType {
				c.addErrorWithCode(superClassExpr, errors.TS2689, fmt.Sprintf("Cannot extend an interface '%s'. Did you mean 'implements'?", genRef.Name.Value))
			} else {
				c.addErrorWithCode(superClassExpr, errors.TS2304, fmt.Sprintf("Cannot find name '%s'.", genRef.Name.Value))
			}
			// The type arguments are checked all the same.
			for _, arg := range genRef.TypeArguments {
				c.resolveTypeAnnotation(arg)
			}
			return
		}
		debugPrintf("// [Checker Class] Found generic base constructor '%s': %T\n", genRef.Name.Value, baseConstructor)

		// Properly instantiate the generic constructor with type arguments
		if baseConstructor == types.Any {
			for _, arg := range genRef.TypeArguments {
				c.resolveTypeAnnotation(arg)
			}
			constructorType = types.Any
		} else if len(genRef.TypeArguments) > 0 {
			if checkerDebug {
				debugPrintf("// [Checker Class] Instantiating generic base constructor with %d type args\n", len(genRef.TypeArguments))
			}

			// Resolve type arguments to types
			resolvedTypeArgs := make([]types.Type, len(genRef.TypeArguments))
			for i, typeArg := range genRef.TypeArguments {
				resolvedTypeArgs[i] = c.resolveTypeAnnotation(typeArg)
				if resolvedTypeArgs[i] == nil {
					resolvedTypeArgs[i] = types.Any // its error is already reported
				}
				if checkerDebug {
					debugPrintf("// [Checker Class] Resolved type arg %d: %s\n", i, resolvedTypeArgs[i].String())
				}
			}

			genericType, isGeneric := baseConstructor.(*types.GenericType)
			if !isGeneric {
				c.addErrorWithCode(superClassExpr, errors.TS2315, fmt.Sprintf("Type '%s' is not generic.", genRef.Name.Value))
				return
			}
			instantiatedConstructor := c.instantiateGenericType(genericType, resolvedTypeArgs, nil)
			constructorType = instantiatedConstructor
		} else {
			// No type arguments provided, use base constructor as-is
			constructorType = baseConstructor
		}
		exists = true
		debugPrintf("// [Checker Class] Set constructorType and exists=true for GenericTypeRef\n")
		// Also resolve superType via type annotation for generic refs
		superType = c.resolveTypeAnnotation(superClassExpr)
	} else {
		// For other expressions (member expressions, call expressions, etc.), visit as expression.
		//
		// Class declarations are checked in Pass 1, before top-level `const`/`let`/`var`
		// bindings are defined in the environment (Pass 2). A superclass expression like
		// `lib.default.Base` needs to resolve the outer-scope identifier `lib`, which may
		// not exist yet at this point even though it's perfectly valid JS/TS. Temporarily
		// allow forward references (treating not-yet-defined identifiers as `any`, same as
		// method bodies already do - see checkMethodBodyWithContext) so the base identifier
		// doesn't spuriously fail with "cannot find name" during Pass 1.
		if member, ok := superClassExpr.(*parser.MemberExpression); ok {
			if name, ok := member.Property.(*parser.Identifier); ok {
				if c.settleQualifiedBase(member.Object, name) {
					c.basesInProgress = append(c.basesInProgress, deferredHeritageCheck{env: c.env, instance: instanceType, base: superClassExpr})
					return
				}
				errorsBefore = len(c.errors)
			}
		}
		savedAllowForwardReferences := c.allowForwardReferences
		c.allowForwardReferences = true
		debugPrintf("// [Checker Class] Processing 'else' branch for superclass expression: %T\n", superClassExpr)
		reported := len(c.errors)
		c.visit(superClassExpr)
		c.allowForwardReferences = savedAllowForwardReferences
		constructorType = superClassExpr.GetComputedType()
		if constructorType == nil || constructorType == types.Never && len(c.errors) > reported {
			// What could not be found was reported by the visit.
			constructorType = types.Any
		}
		if awaitsDeclaration(superClassExpr) && constructorType == types.Any && c.deferMethodBodies && len(c.errors) == reported {
			// A mixin application of a function, or a member of a variable,
			// that Pass 2 declares: wired once it is
			// (wireDeferredClassBases).
			c.deferredHeritageChecks = append(c.deferredHeritageChecks, deferredHeritageCheck{env: c.env, instance: instanceType, wireOnly: true, base: superClassExpr})
		}
		superType = constructorType
		exists = true
	}

	debugPrintf("// [Checker Class] About to check exists flag: exists=%t\n", exists)
	if !exists {
		debugPrintf("// [Checker Class] ERROR: exists = false after constructor resolution\n")
		c.addError(superClassExpr, "superclass is not defined")
		return
	}
	debugPrintf("// [Checker Class] Constructor resolution successful, exists = true\n")

	// An intersection of constructors (a mixin application's result) is
	// extended through the constructor it stands for.
	if it, isIt := types.GetEffectiveType(constructorType).(*types.IntersectionType); isIt {
		if ctor := c.intersectionConstructor(it); ctor != nil {
			constructorType, superType = ctor, ctor
		}
	}
	// A base whose type is a type parameter (a mixin's `superClass: T`, T
	// extends Constructor<Base>) is constructed through its constraint, as
	// tsc's getBaseConstructorTypeOfClass resolves the apparent type.
	if tp, isTP := constructorType.(*types.TypeParameterType); isTP {
		if base, isObj := types.GetEffectiveType(c.baseConstraint(tp, 0)).(*types.ObjectType); isObj && len(base.ConstructSigs()) > 0 {
			constructorType, superType = base, base
			if c.mixinBases == nil {
				c.mixinBases = map[*types.ObjectType]types.Type{}
			}
			c.mixinBases[instanceType] = tp
		}
	}

	if ctor := c.defaultGenericConstructor(constructorType); ctor != nil {
		if c.basesWithoutArguments == nil {
			c.basesWithoutArguments = map[*types.ObjectType]parser.Expression{}
		}
		c.basesWithoutArguments[instanceType] = superClassExpr
		constructorType, superType = ctor, ctor
	}

	// Verify constructorType is a constructor (class or function)
	var superObjType *types.ObjectType
	var ok bool

	// Handle ObjectType (regular classes and functions) and GenericType (generic classes)
	switch ct := constructorType.(type) {
	case *types.ObjectType:
		superObjType = ct
		ok = true
	case *types.GenericType:
		// For generic classes, we need to use the constructor from the generic
		// For now, we'll accept the generic type and extract its constructor later
		// TODO: Properly instantiate the generic constructor with type arguments
		debugPrintf("// [Checker Class] Constructor is a GenericType, accepting as valid class\n")
		// Create a placeholder ObjectType for now
		superObjType = types.NewObjectType()
		ok = true
	case *types.InstantiatedType:
		// Instantiated generic type (e.g., Agent<MyState, MyResult>)
		debugPrintf("// [Checker Class] Constructor is an InstantiatedType, accepting as valid class\n")
		if subst := ct.Substitute(); subst != nil {
			if objType, isObj := subst.(*types.ObjectType); isObj {
				superObjType = objType
			} else {
				superObjType = types.NewObjectType()
			}
		} else {
			superObjType = types.NewObjectType()
		}
		ok = true
	default:
		// If the type is 'any' (e.g., from unresolved cross-module import), allow it
		if constructorType == types.Any {
			debugPrintf("// [Checker Class] Constructor type is any, accepting as valid class\n")
			superObjType = types.NewObjectType()
			ok = true
		} else {
			ok = false
		}
	}

	if !ok {
		c.reportNonConstructorBase(superClassExpr, constructorType)
		return
	}

	// Check if it has constructor signatures or call signatures
	// Classes have ConstructSignatures, functions have CallSignatures (and can be used as constructors in JS)
	if constructorType, ok := constructorType.(*types.ObjectType); ok {
		hasConstructor := len(constructorType.ConstructSigs()) > 0
		hasCallable := len(constructorType.CallSigs()) > 0

		if !hasConstructor && !hasCallable {
			c.reportNonConstructorBase(superClassExpr, constructorType)
			return
		}

		// Accept both class constructors and callable functions as valid superclasses
		debugPrintf("// [Checker Class] Superclass is callable: hasConstructor=%t, hasCallable=%t\n", hasConstructor, hasCallable)
	}

	// For simple identifiers, we can get the instance type by name
	// For generic applications, the superType should already be the instance type
	var superInstanceType *types.ObjectType
	if ident, ok := superClassExpr.(*parser.Identifier); ok {
		if superInstanceType = c.getClassInstanceType(ident.Value); superInstanceType == nil {
			superInstanceType = c.defaultGenericInstance(ident)
		}
		if superInstanceType == nil {
			// Try to extract instance type from constructor's return type
			if objType, isObjType := constructorType.(*types.ObjectType); isObjType {
				if len(objType.ConstructSigs()) > 0 && objType.ConstructSigs()[0].ReturnType != nil {
					// Use the constructor's return type as the instance type
					if instType, ok := objType.ConstructSigs()[0].ReturnType.(*types.ObjectType); ok {
						debugPrintf("// [Checker Class] Extracted instance type from constructor return type for '%s'\n", ident.Value)
						superInstanceType = instType
					} else {
						debugPrintf("// [Checker Class] Constructor return type is not ObjectType for '%s', using placeholder\n", ident.Value)
						superInstanceType = types.NewObjectType()
					}
				} else if len(objType.CallSigs()) > 0 {
					debugPrintf("// [Checker Class] Using placeholder instance type for function constructor '%s'\n", ident.Value)
					superInstanceType = types.NewObjectType()
				} else {
					// Fallback: use empty ObjectType rather than failing
					debugPrintf("// [Checker Class] No signatures found for '%s', using empty instance type\n", ident.Value)
					superInstanceType = types.NewObjectType()
				}
			} else if genericType, isGeneric := constructorType.(*types.GenericType); isGeneric {
				// Generic class constructor - extract instance type from body's ConstructSignatures
				if inst := c.defaultGenericInstance(ident); inst != nil {
					superInstanceType = inst
				} else if bodyObj, ok := genericType.Body.(*types.ObjectType); ok {
					if len(bodyObj.ConstructSigs()) > 0 && bodyObj.ConstructSigs()[0].ReturnType != nil {
						if instType, ok := bodyObj.ConstructSigs()[0].ReturnType.(*types.ObjectType); ok {
							debugPrintf("// [Checker Class] Extracted instance type from generic constructor body for '%s'\n", ident.Value)
							superInstanceType = instType
						} else {
							superInstanceType = types.NewObjectType()
						}
					} else {
						superInstanceType = types.NewObjectType()
					}
				} else {
					superInstanceType = types.NewObjectType()
				}
			} else {
				// Non-ObjectType constructor (e.g., types.Any from unresolved import)
				debugPrintf("// [Checker Class] Non-ObjectType constructor for '%s', using placeholder\n", ident.Value)
				superInstanceType = types.NewObjectType()
			}
		}
	} else {
		// For generic applications (e.g., extends Agent<any, any>), extract instance type
		// from the constructor's ConstructSignatures return type
		extracted := false
		if superObjType != nil && len(superObjType.ConstructSigs()) > 0 {
			if retType := superObjType.ConstructSigs()[0].ReturnType; retType != nil {
				if instType, ok := retType.(*types.ObjectType); ok {
					debugPrintf("// [Checker Class] Extracted instance type from generic constructor return type\n")
					superInstanceType = instType
					extracted = true
				}
			}
		}
		if !extracted {
			// Fallback: try superType directly
			if instType, ok := superType.(*types.ObjectType); ok {
				superInstanceType = instType
			} else {
				superInstanceType = superObjType
			}
		}
	}

	if constructorType == types.Any && len(c.errors) == errorsBefore {
		superInstanceType = newAnyBaseInstance()
	}

	// Set inheritance relationship in class metadata
	if instanceType.ClassMeta != nil {
		// For simple inheritance, use the identifier name; for generic, use the string representation
		superClassName := superClassExpr.String()
		if ident, ok := superClassExpr.(*parser.Identifier); ok {
			superClassName = ident.Value
		}
		// Store both the name and the resolved constructor type for efficient super call resolution
		instanceType.ClassMeta.SetSuperClassWithConstructor(superClassName, constructorType)
		// A class whose constructor is private cannot be extended, except
		// by a class declared inside it.
		if base, ok := constructorType.(*types.ObjectType); ok && base.ClassMeta != nil && base.ClassMeta.ConstructorAccess == types.AccessPrivate && !c.insideClassDecl(base.ClassMeta, superClassExpr) {
			c.addErrorWithCode(superClassExpr, "TS2675", fmt.Sprintf("Cannot extend a class '%s'. Class constructor is marked as private.", superClassName))
		}
	}

	// Add superclass to BaseTypes for structural inheritance
	instanceType.Materialize()
	// A mixin constructor builds an intersection (`C & Base`): each of its
	// object members is a base.
	if parts := intersectionInstanceParts(superObjType); parts != nil {
		instanceType.BaseTypes = append(instanceType.Bases(), parts...)
		for _, part := range parts {
			c.inheritBaseIndexSignatures(instanceType, part)
		}
		return
	}
	if hasBaseType(superInstanceType, instanceType) {
		// A class that extends itself through its bases (TS2506) has none.
		return
	}
	instanceType.BaseTypes = append(instanceType.Bases(), superInstanceType)
	c.inheritBaseIndexSignatures(instanceType, superInstanceType)

	if checkerDebug {
		debugPrintf("// [Checker Class] Successfully set up inheritance: %s extends %s\n", instanceType.GetClassName(), superClassExpr.String())
	}
}

// registerInterfaceImplementation registers that a class implements an interface (without validation)
func (c *Checker) registerInterfaceImplementation(instanceType *types.ObjectType, interfaceName string) {
	if checkerDebug {
		debugPrintf("// [Checker Class] Registering interface implementation: %s implements %s\n", instanceType.GetClassName(), interfaceName)
	}

	// Check if interface exists
	interfaceType, exists := c.env.ResolveType(interfaceName)
	if !exists {
		// An unresolvable implements target is reported where the clause is
		// resolved (TS2304); qualified names are not resolved here (FIXME).
		return
	}

	// Verify interfaceType is an interface (ObjectType without constructor signatures)
	if _, ok := interfaceType.(*types.ObjectType); !ok {
		return // a generic or merged interface: not modelled here
	}

	// Add interface to class metadata
	if instanceType.ClassMeta != nil {
		instanceType.ClassMeta.AddImplementedInterface(interfaceName)
	}

	// An implemented interface is no base type: the class does not get its
	// members (it has to declare them), and an interface may extend the very
	// class that implements it, which as a base would be a cycle.

	if checkerDebug {
		debugPrintf("// [Checker Class] Successfully registered interface implementation: %s implements %s\n", instanceType.GetClassName(), interfaceName)
	}
}

// checkImplementsClause checks a class against one interface it implements.
func (c *Checker) checkImplementsClause(body *parser.ClassBody, instanceType *types.ObjectType, interfaceName string, errNode parser.Node) {
	if checkerDebug {
		debugPrintf("// [Checker Class] Validating deferred interface implementation: %s implements %s\n", instanceType.GetClassName(), interfaceName)
	}

	// Check if interface exists (should exist since we registered it earlier)
	interfaceType, exists := c.env.ResolveType(interfaceName)
	if !exists {
		// FIXME: qualified names in an implements clause are not resolved
		// here; only a plain unresolvable name is reported.
		if isPlainIdentifierName(interfaceName) && errNode != nil {
			if _, _, isValue := c.env.Resolve(interfaceName); !isValue {
				c.addErrorWithCode(errNode, errors.TS2304, fmt.Sprintf("Cannot find name '%s'.", interfaceName))
			}
		}
		return
	}

	// Verify interfaceType is an interface
	interfaceObjType, ok := interfaceType.(*types.ObjectType)
	if !ok {
		return // a generic or merged interface: not modelled here
	}

	// Now validate that the class actually implements the interface
	c.validateInterfaceImplementation(body, instanceType, interfaceObjType, interfaceName, errNode)

	if checkerDebug {
		debugPrintf("// [Checker Class] Successfully validated interface implementation: %s implements %s\n", instanceType.GetClassName(), interfaceName)
	}
}

// getClassInstanceType retrieves the instance type for a given class name
func (c *Checker) getClassInstanceType(className string) *types.ObjectType {
	// Try to resolve class type alias first
	if classType, exists := c.env.ResolveType(className); exists {
		if objType, ok := classType.(*types.ObjectType); ok && objType.IsClassInstance() {
			return objType
		}
	}
	return nil
}

// checkSuperExpression validates super expressions and determines their type
func (c *Checker) checkSuperExpression(node *parser.SuperExpression) {
	debugPrintf("// [Checker SuperExpr] Checking super expression\n")

	// Super is valid in three contexts:
	// 1. Within a class (for accessing parent class members)
	// 2. Within an object method (for accessing prototype chain)
	// 3. In eval code called from a method context (allowSuperInEval)
	if c.currentClassContext == nil && !c.inObjectMethod && !c.allowSuperInEval {
		c.addErrorWithCode(node, "TS2660", "'super' can only be referenced in members of derived classes or object literal expressions.")
		node.SetComputedType(types.Any)
		return
	}

	// For eval contexts with super allowed, use 'any' type since we don't have compile-time class info
	if c.allowSuperInEval && c.currentClassContext == nil {
		node.SetComputedType(types.Any)
		debugPrintf("// [Checker SuperExpr] Super in eval context: using 'any' type\n")
		return
	}

	// If we're in an object method (not a class), super refers to the prototype
	// For type checking purposes, we'll use 'any' since the prototype is dynamic
	if c.inObjectMethod && c.currentClassContext == nil {
		// In object methods, super accesses the prototype chain dynamically
		// We can't statically determine the type, so use 'any'
		node.SetComputedType(types.Any)
		debugPrintf("// [Checker SuperExpr] Super in object method: using 'any' type\n")
		return
	}

	// Get the current class metadata - use currentClassInstanceType from the context
	// instead of looking it up by name to avoid timing issues
	classInstanceType := c.currentClassInstanceType
	if classInstanceType == nil || classInstanceType.ClassMeta == nil {
		// Reached from a computed property name, outside the class body proper.
		c.reportSuperInComputedName(node)
		node.SetComputedType(types.Any)
		return
	}

	// Check if the current class has a superclass
	superClassName := classInstanceType.ClassMeta.SuperClassName
	if superClassName == "" {
		c.reportSuperWithoutBase(node, classInstanceType, false)
		node.SetComputedType(types.Any)
		return
	}

	// If the superclass expression itself only resolved to 'any' (e.g. a class
	// declaration processed before the outer-scope value it extends has a known
	// type - see handleClassInheritance's forward-reference handling), super
	// member access is unchecked, same as TypeScript does for `extends <any>`.
	if classInstanceType.ClassMeta.SuperConstructorType == types.Any {
		node.SetComputedType(types.Any)
		debugPrintf("// [Checker SuperExpr] Superclass constructor type is 'any', using 'any' for super\n")
		return
	}

	// In a static method `super` is the superclass constructor, whose members
	// are the static ones.
	if c.currentClassContext != nil && c.currentClassContext.ContextType == types.AccessContextStaticMethod {
		if superCtor, _, found := c.env.Resolve(superClassName); found && superCtor != nil {
			node.SetComputedType(superCtor)
		} else {
			node.SetComputedType(types.Any)
		}
		return
	}

	// Get the superclass instance type. For a simple identifier superclass this
	// resolves by name; for a non-identifier superclass expression (e.g.
	// `class Sub extends lib.default.Base`), SuperClassName is just the
	// expression's string form and won't resolve as a class name, so fall back
	// to the instance type already computed and stored in BaseTypes[0] by
	// handleClassInheritance (superclass is always added there first, before
	// any implemented interfaces).
	superInstanceType := c.getClassInstanceType(superClassName)
	if superInstanceType == nil && len(classInstanceType.Bases()) > 0 {
		if baseObjType, ok := classInstanceType.Bases()[0].(*types.ObjectType); ok {
			superInstanceType = baseObjType
		}
	}
	if superInstanceType == nil {
		c.addError(node, fmt.Sprintf("could not resolve superclass '%s'", superClassName))
		node.SetComputedType(types.Any)
		return
	}

	// Set the computed type to the superclass instance type
	// This allows super.method() and super() calls to work correctly
	node.SetComputedType(superInstanceType)
	if checkerDebug {
		debugPrintf("// [Checker SuperExpr] Super expression type: %s\n", superInstanceType.String())
	}
}

// validateInterfaceImplementation checks that a class properly implements an
// interface. Like tsc's issueMemberSpecificError, a failure is reported on each
// member of the class that does not fit (TS2416), and on the class (TS2420) only
// when no member explains it.
func (c *Checker) validateInterfaceImplementation(body *parser.ClassBody, classType *types.ObjectType, interfaceType *types.ObjectType, interfaceName string, errNode parser.Node) {
	// `this` is a type parameter on both sides, as in checkInterfaceExtends:
	// `next(): Impl` does not implement `next(): this`.
	this := &types.TypeParameterType{Parameter: &types.TypeParameter{Name: "this", Constraint: classType}}
	if seen, ok := c.withThisArgument(interfaceType, this).(*types.ObjectType); ok {
		interfaceType = seen
	}
	compatible := func(classProperty, interfaceProperty types.Type) bool {
		return c.isCompatibleWithInterfaceProperty(c.bindReceiver(classProperty, this), c.bindReceiver(interfaceProperty, this))
	}
	className := classType.GetClassName()
	debugPrintf("// [Checker Class] Validating interface implementation: %s implements %s\n", className, interfaceName)

	head := fmt.Sprintf("Class '%s' incorrectly implements interface '%s'.", className, interfaceName)
	report := func(detail string) {
		if c.reportMembersNotAssignable(className, interfaceName, body, classType, interfaceType, compatible) {
			return
		}
		msg := head + "\n  " + detail
		if errNode != nil {
			c.addErrorWithCode(errNode, errors.TS2420, msg)
		} else {
			c.addErrorWithCode(nil, errors.TS2420, msg)
		}
	}

	// Check that all interface properties are implemented
	// The class's own members and its superclasses'.
	classProps := make(map[string]types.Type, len(classType.Props()))
	for _, base := range classType.Bases() {
		if baseObj, ok := c.resolveStructural(base).(*types.ObjectType); ok && baseObj.IsClassInstance() {
			for name, t := range baseObj.GetEffectiveProperties() {
				classProps[name] = t
			}
		}
	}
	for name, t := range classType.Props() {
		classProps[name] = t
	}
	for _, propName := range types.SortedPropertyNames(interfaceType.GetEffectiveProperties()) {
		propType := interfaceType.GetEffectiveProperties()[propName]
		classProperty, hasProp := classProps[propName]
		if !hasProp {
			if interfaceType.IsPropertyOptional(propName) {
				continue
			}
			report(fmt.Sprintf("Property '%s' is missing in type '%s' but required in type '%s'.", propName, className, interfaceName))
			return
		}

		// Check type compatibility - handle generic methods specially
		if !compatible(classProperty, propType) {
			report(fmt.Sprintf("Types of property '%s' are incompatible.", propName))
			return
		}
	}

	// Check that all interface call signatures are implemented
	// For classes, this typically means checking methods
	for _, interfaceSig := range interfaceType.CallSigs() {
		// For method implementations, we need to check if the class has compatible methods
		// This is a simplified check - a full implementation would need more sophisticated matching
		if checkerDebug {
			debugPrintf("// [Checker Class] Interface %s requires call signature: %s\n", interfaceName, interfaceSig.String())
		}
	}

	debugPrintf("// [Checker Class] Interface implementation validation completed for %s implements %s\n", className, interfaceName)
}

// isCompatibleWithInterfaceProperty checks if a class property is compatible with an interface property
// This handles the special case where the interface has a generic method (GenericType)
// and the class has a concrete method implementation (ObjectType with call signatures)
func (c *Checker) isCompatibleWithInterfaceProperty(classProperty, interfaceProperty types.Type) bool {
	// First try the standard assignability check
	if c.rel.IsAssignable(classProperty, interfaceProperty) {
		return true
	}

	// Handle the case where interface has a generic method (GenericType)
	// and class has a method implementation (ObjectType with call signatures)
	if genericType, ok := interfaceProperty.(*types.GenericType); ok {
		// Interface property is a generic method like transform<T, U>(...)
		if checkerDebug {
			debugPrintf("// [Checker Class] Interface property is GenericType: %s\n", genericType.String())
		}

		// Class property should be a callable ObjectType
		classObjType, ok := classProperty.(*types.ObjectType)
		if !ok || !classObjType.IsCallable() {
			return false
		}

		// Get the underlying function type from the generic type's body
		bodyObjType, ok := genericType.Body.(*types.ObjectType)
		if !ok || !bodyObjType.IsCallable() {
			return false
		}

		// Compare call signatures structurally (ignoring type parameters)
		// For now, just check that both have call signatures with matching arity
		classSigs := classObjType.GetCallSignatures()
		bodySigs := bodyObjType.GetCallSignatures()

		if len(classSigs) == 0 || len(bodySigs) == 0 {
			return false
		}

		// Compare the first signature (simplified check)
		classSig := classSigs[0]
		bodySig := bodySigs[0]

		// Check parameter count matches
		if len(classSig.ParameterTypes) != len(bodySig.ParameterTypes) {
			if checkerDebug {
				debugPrintf("// [Checker Class] Parameter count mismatch: class has %d, interface has %d\n",
					len(classSig.ParameterTypes), len(bodySig.ParameterTypes))
			}
			return false
		}

		debugPrintf("// [Checker Class] Generic method compatibility check passed\n")
		return true
	}

	return false
}

// inferReturnType determines the return type of a function
func (c *Checker) inferReturnType(fn *parser.FunctionLiteral) types.Type {
	if fn.ReturnTypeAnnotation != nil {
		// If the function has type parameters, create a temporary environment with them
		originalEnv := c.env
		if len(fn.TypeParameters) > 0 {
			typeParamEnv := NewEnclosedEnvironment(c.env)

			// Define each type parameter in the environment
			for i, typeParamNode := range fn.TypeParameters {
				// Resolve default type if present
				var defaultType types.Type
				if typeParamNode.DefaultType != nil {
					defaultType = c.resolveTypeAnnotation(typeParamNode.DefaultType)
				}

				// Create the type parameter
				typeParam := &types.TypeParameter{
					Name:       typeParamNode.Name.Value,
					Const:      typeParamNode.IsConst,
					In:         typeParamNode.IsIn,
					Out:        typeParamNode.IsOut,
					Constraint: types.Any, // Simple constraint for now
					Default:    defaultType,
					Index:      i,
				}

				// Create a type parameter type
				typeParamType := &types.TypeParameterType{
					Parameter: typeParam,
				}

				// Define in the environment
				typeParamEnv.DefineTypeAlias(typeParam.Name, typeParamType)
			}

			// Use the type param environment for resolving return type
			c.env = typeParamEnv
		}

		// Use explicit return type annotation
		returnType := c.definedFunctionScope(fn, fn.ReturnTypeAnnotation).resolve(fn.ReturnTypeAnnotation)

		// Restore original environment
		c.env = originalEnv

		if returnType != nil {
			return returnType
		}
	}

	// For now, return 'any' if no explicit type annotation
	// In a full implementation, we would analyze the function body to infer the return type
	return types.Any
}

// extractParameterTypesFromSignature extracts parameter types from a constructor signature
func (c *Checker) extractParameterTypesFromSignature(sig *parser.ConstructorSignature) []types.Type {
	var paramTypes []types.Type

	for _, param := range sig.Parameters {
		if param.TypeAnnotation != nil {
			// Use explicit type annotation
			paramType := c.resolveTypeAnnotation(param.TypeAnnotation)
			if paramType != nil {
				paramTypes = append(paramTypes, paramType)
			} else {
				paramTypes = append(paramTypes, types.Any)
			}
		} else {
			// No type annotation, use 'any'
			paramTypes = append(paramTypes, types.Any)
		}
	}

	return paramTypes
}

// extractOptionalParamsFromSignature extracts optional parameter flags from a constructor signature
func (c *Checker) extractOptionalParamsFromSignature(sig *parser.ConstructorSignature) []bool {
	optionalParams := make([]bool, len(sig.Parameters))

	for i, param := range sig.Parameters {
		optionalParams[i] = param.Optional
	}

	return optionalParams
}

// extractRestParameterTypeFromSignature extracts rest parameter type from a constructor signature
func (c *Checker) extractRestParameterTypeFromSignature(sig *parser.ConstructorSignature) types.Type {
	if sig.RestParameter == nil {
		return nil
	}

	if sig.RestParameter.TypeAnnotation != nil {
		// Use explicit type annotation
		restType := c.resolveTypeAnnotation(sig.RestParameter.TypeAnnotation)
		if restType != nil {
			return restType
		}
	}

	// Default to any[] for rest parameters
	return &types.ArrayType{ElementType: types.Any}
}

// validateMethodSignature validates a method signature's types
func (c *Checker) validateMethodSignature(sig *parser.MethodSignature) {
	ctx := &FunctionCheckContext{
		FunctionName:         c.extractPropertyName(sig.Key),
		TypeParameters:       sig.TypeParameters,
		Parameters:           sig.Parameters,
		RestParameter:        sig.RestParameter,
		ReturnTypeAnnotation: sig.ReturnTypeAnnotation,
		Body:                 nil,
	}
	resolvedSig, _, _, _, _, _ := c.resolveFunctionParameters(ctx)
	if resolvedSig == nil {
		c.addError(sig.Key, fmt.Sprintf("invalid method signature '%s'", c.extractPropertyName(sig.Key)))
	}
}

// synthesizeParameterProperties creates PropertyDefinition nodes for constructor parameter properties
// This allows parameter properties to be processed by the regular property checking logic
func (c *Checker) synthesizeParameterProperties(body *parser.ClassBody) {
	// Find the constructor method
	var constructor *parser.MethodDefinition
	for _, method := range body.Methods {
		if method.Kind == "constructor" {
			constructor = method
			break
		}
	}

	if constructor == nil || constructor.Value == nil {
		return // No constructor or no function literal
	}

	// Process constructor parameters
	for _, param := range constructor.Value.Parameters {
		// Check if this parameter has property modifiers
		if param.IsPublic || param.IsPrivate || param.IsProtected || param.IsReadonly {
			// Create a synthetic PropertyDefinition for this parameter property
			propDef := &parser.PropertyDefinition{
				Token:          param.Token,
				Key:            param.Name,           // Use parameter name as property key
				Value:          nil,                  // Parameter properties have no initializer
				TypeAnnotation: param.TypeAnnotation, // Use parameter's type annotation
				Optional:       param.Optional,       // Parameter properties inherit optional status
				IsStatic:       false,                // Parameter properties are always instance properties
				Readonly:       param.IsReadonly,
				IsPublic:       param.IsPublic,
				IsPrivate:      param.IsPrivate,
				IsProtected:    param.IsProtected,
			}

			// Add this synthetic property to the class body
			body.Properties = append(body.Properties, propDef)
			if c.parameterProperties == nil {
				c.parameterProperties = map[*parser.PropertyDefinition]bool{}
			}
			c.parameterProperties[propDef] = true

			debugPrintf("// [Checker Class] Synthesized parameter property '%s' (public: %t, private: %t, protected: %t, readonly: %t)\n",
				param.Name.Value, param.IsPublic, param.IsPrivate, param.IsProtected, param.IsReadonly)
		}
	}
}

// bodyContainsReturn checks if a block statement contains at least one return statement
// (with or without a value). A bare `return` is valid in a getter — it returns undefined.
// This is a shallow check — it only looks at top-level statements and if/else branches.
func bodyContainsReturn(body *parser.BlockStatement) bool {
	for _, stmt := range body.Statements {
		if containsReturnWithValue(stmt) {
			return true
		}
	}
	return false
}

func containsReturnWithValue(node parser.Node) bool {
	switch n := node.(type) {
	case *parser.ReturnStatement:
		_ = n
		return true // bare `return` counts — getter returns undefined
	case *parser.IfStatement:
		if n.Consequence != nil && containsReturnWithValue(n.Consequence) {
			return true
		}
		if n.Alternative != nil && containsReturnWithValue(n.Alternative) {
			return true
		}
	case *parser.BlockStatement:
		for _, s := range n.Statements {
			if containsReturnWithValue(s) {
				return true
			}
		}
	case *parser.ExpressionStatement:
		// Not a return
	}
	return false
}

// deferredHeritageCheck is an `extends <identifier>` clause whose name was not
// yet bound when the class was processed.
type deferredHeritageCheck struct {
	expr *parser.Identifier
	env  *Environment
	// instance is the class whose base expr names; wired once the
	// top-level binding has a type (see wireDeferredClassBases).
	instance *types.ObjectType
	// wireOnly marks a let/const declared above the class: it is only
	// wired, its existence was settled.
	wireOnly bool
	// base is a call base (`extends Mixin(Base)`) that read functions
	// Pass 2 had not declared yet; wired with it instead of expr.
	base parser.Expression
}

// reportNonConstructorBase reports TS2507 when the value of an extends clause
// is something TypeScript cannot construct. Types we cannot judge reliably
// (type parameters, unions, intersections, ...) are given the benefit of the
// doubt, and `extends null` is legal.
func (c *Checker) reportNonConstructorBase(expr parser.Expression, t types.Type) {
	switch bt := t.(type) {
	case *types.ObjectType:
		if len(bt.ConstructSigs()) > 0 {
			return
		}
		// Built-in constructors are modelled as callable types with a
		// prototype; a plain function cannot be extended.
		if _, hasProto := bt.EffectiveProperty("prototype"); hasProto || (bt.IsClassConstructor()) {
			return
		}
		// An interface `new(...)` member is modeled as a property named "new".
		if _, ok := bt.Props()["new"]; ok {
			return
		}
	case *types.Primitive:
		if bt == types.Null || bt == types.Any || bt == types.Unknown {
			return
		}
	case *types.LiteralType:
	default:
		return
	}
	c.addErrorWithCode(expr, errors.TS2507, fmt.Sprintf("Type '%s' is not a constructor function type.", t.String()))
}

// runDeferredHeritageChecks resolves `extends <identifier>` clauses recorded
// while the class was processed, now that all declarations are bound.
func (c *Checker) runDeferredHeritageChecks() {
	for _, check := range c.deferredHeritageChecks {
		if check.wireOnly {
			continue
		}
		name := check.expr.Value
		if _, _, found := check.env.Resolve(name); found {
			resolved, _, _ := check.env.Resolve(name)
			c.reportNonConstructorBase(check.expr, resolved)
			continue
		}
		if c.getBuiltinType(name) != nil {
			continue
		}
		c.addCannotFindNameError(check.expr, check.env, name)
	}
	c.deferredHeritageChecks = nil
}

// inheritedClassMemberNames lists the member names a class inherits from its
// base classes, for spelling suggestions.
func (c *Checker) inheritedClassMemberNames(instanceType *types.ObjectType, isStatic bool) []string {
	var names []string
	seenObj := make(map[*types.ObjectType]bool)
	var collect func(obj *types.ObjectType)
	collect = func(obj *types.ObjectType) {
		if obj == nil || seenObj[obj] {
			return
		}
		seenObj[obj] = true
		for _, name := range types.SortedPropertyNames(obj.Props()) {
			names = append(names, name)
		}
		if isStatic {
			if obj.ClassMeta != nil {
				if baseCtor, ok := obj.ClassMeta.SuperConstructorType.(*types.ObjectType); ok {
					collect(baseCtor)
				}
			}
			return
		}
		for _, baseType := range obj.Bases() {
			if baseObj, ok := baseType.(*types.ObjectType); ok {
				collect(baseObj)
			}
		}
	}
	if isStatic {
		if instanceType.ClassMeta != nil {
			if baseCtor, ok := instanceType.ClassMeta.SuperConstructorType.(*types.ObjectType); ok {
				collect(baseCtor)
			}
		}
		return names
	}
	for _, baseType := range instanceType.Bases() {
		if baseObj, ok := baseType.(*types.ObjectType); ok {
			collect(baseObj)
		}
	}
	return names
}

// isWideningInitializer reports whether an initializer expression produces a
// type whose literal parts are widened when it initializes a mutable location
// (literals, object/array literals and conditionals of them).
func isWideningInitializer(node parser.Node) bool {
	switch n := node.(type) {
	case *parser.ObjectLiteral, *parser.ArrayLiteral:
		return true
	case *parser.TernaryExpression:
		return isWideningInitializer(n.Consequence) && isWideningInitializer(n.Alternative)
	}
	return isFreshLiteralExpression(node)
}

// inheritStaticMembers makes the static side of a derived class see the static
// members of its base class: the base constructor type becomes a base type of
// the derived constructor type.
func (c *Checker) inheritStaticMembers(constructorType, instanceType *types.ObjectType) {
	if constructorType == nil || instanceType == nil || instanceType.ClassMeta == nil {
		return
	}
	for _, base := range instanceType.Bases() {
		if isAnyBaseInstance(base) {
			c.inheritBaseIndexSignatures(constructorType, base)
			return
		}
	}
	baseCtor, ok := c.resolveStructural(instanceType.ClassMeta.SuperConstructorType).(*types.ObjectType)
	if !ok || baseCtor == nil || baseCtor == constructorType {
		return
	}
	for _, existing := range constructorType.Bases() {
		if existing == types.Type(baseCtor) {
			return
		}
	}
	constructorType.Materialize()
	constructorType.BaseTypes = append(constructorType.Bases(), baseCtor)
}

// resolveTypeofInMembers resolves `typeof x` queries (and conditional types
// waiting on them, like `ReturnType<typeof x>`) that member annotations could
// not resolve while the class was hoisted, before x had a type.
func (c *Checker) resolveTypeofInMembers(instance *types.ObjectType) {
	if instance == nil {
		return
	}
	for name, propType := range instance.Props() {
		if resolved := c.resolveTypeofInType(propType); resolved != propType {
			instance.SetProperty(name, resolved)
		}
		if fn, ok := instance.Props()[name].(*types.ObjectType); ok {
			for _, sig := range fn.CallSigs() {
				for i, paramType := range sig.ParameterTypes {
					sig.ParameterTypes[i] = c.resolveTypeofInType(paramType)
				}
				sig.ReturnType = c.resolveTypeofInType(sig.ReturnType)
			}
		}
	}
}

// addAmbientMethodSignatures adds the method signatures of an ambient class
// (`declare class`, or a class in a `declare namespace`) as members: with no
// implementations, the signatures are the methods, and repeated names are
// overloads. Abstract and optional signatures are added by the caller.
func (c *Checker) addAmbientMethodSignatures(body *parser.ClassBody, static bool, target *types.ObjectType) {
	if body == nil || body != c.ambientClassBody {
		return
	}
	var order []string
	byName := map[string][]*parser.MethodSignature{}
	for _, sig := range body.MethodSigs {
		if sig.IsStatic != static || sig.IsAbstract || sig.Optional || sig.Key == nil || isAccessorSignature(sig) {
			continue
		}
		name, known := getMethodKeyString(sig.Key)
		if !known {
			continue
		}
		if _, seen := byName[name]; !seen {
			order = append(order, name)
		}
		byName[name] = append(byName[name], sig)
	}
	for _, name := range order {
		if _, exists := target.Props()[name]; exists {
			continue // an implementation (or accessor) already defines it
		}
		sigs := byName[name]
		var methodType types.Type
		if len(sigs) == 1 {
			methodType = c.inferMethodTypeFromSignature(sigs[0])
		} else {
			merged := types.NewObjectType()
			for _, sig := range sigs {
				if callSigs, ok := overloadableCallSignatures(c.inferMethodTypeFromSignature(sig)); ok {
					merged.Materialize()
					merged.CallSignatures = append(merged.CallSigs(), callSigs...)
				}
			}
			methodType = merged
		}
		first := sigs[0]
		access := c.getAccessLevel(first.IsPublic, first.IsPrivate, first.IsProtected)
		target.WithClassMethod(name, methodType, access, static, false)
	}
}

// hasAnnotatedSetter reports whether body has a setter for name whose
// parameter has a type annotation.
func hasAnnotatedSetter(body *parser.ClassBody, name string, static bool) bool {
	for _, m := range body.Methods {
		if m != nil && m.Kind == "setter" && m.IsStatic == static && m.Value != nil {
			if n, ok := getMethodKeyString(m.Key); ok && n == name {
				for _, p := range m.Value.Parameters {
					if p != nil && p.TypeAnnotation != nil {
						return true
					}
				}
			}
		}
	}
	return false
}

// inheritSetterAnnotations gives a getter with no return type annotation
// the parameter annotation of its setter: tsc types the accessor pair by
// the setter's annotation then, and checks the getter's returns against it.
func inheritSetterAnnotations(body *parser.ClassBody) {
	if body == nil {
		return
	}
	for _, g := range body.Methods {
		if g == nil || g.Kind != "getter" || g.Value == nil || g.Value.ReturnTypeAnnotation != nil {
			continue
		}
		name, ok := accessorKeyText(g.Key)
		if !ok {
			continue
		}
		for _, s := range body.Methods {
			if s == nil || s.Kind != "setter" || s.IsStatic != g.IsStatic || s.Value == nil || len(s.Value.Parameters) == 0 {
				continue
			}
			if sn, ok := accessorKeyText(s.Key); ok && sn == name {
				if p := s.Value.Parameters[0]; p != nil && p.TypeAnnotation != nil {
					// FIXME: a type query (`typeof y`) used as the getter's
					// return annotation resolves to a different type than in
					// the setter's parameter, so it is left out for now.
					if _, query := p.TypeAnnotation.(*parser.TypeofTypeExpression); !query {
						g.Value.ReturnTypeAnnotation = p.TypeAnnotation
					}
				}
				break
			}
		}
	}
}

// accessorKeyText names an accessor's key for pairing a getter with its
// setter: the static name, or for a late-bound computed key (an entity name
// such as `[E.A]`) the key's text, which names the same member when it is
// the same name. Other computed keys (`[1 << 6]`) name no member.
func accessorKeyText(key parser.Expression) (string, bool) {
	if name, ok := getMethodKeyString(key); ok {
		return name, true
	}
	if ck, ok := key.(*parser.ComputedPropertyName); ok && entityNameText(ck.Expr) != "" {
		return "[" + entityNameText(ck.Expr) + "]", true
	}
	return "", false
}

// isPlainIdentifierName reports whether a heritage name is a single
// identifier rather than a qualified or parenthesized one.
func isPlainIdentifierName(name string) bool {
	return name != "" && !strings.ContainsAny(name, ".()<>[] ")
}

// declaredConstructorAccess is the accessibility of a class's constructor:
// that of its constructor declarations, or, without one, the base class's
// (the inherited constructor keeps its declaration).
func (c *Checker) declaredConstructorAccess(body *parser.ClassBody, instanceType *types.ObjectType) types.AccessModifier {
	if body != nil {
		for _, m := range body.Methods {
			if m == nil || m.Kind != "constructor" {
				continue
			}
			switch {
			case m.IsPrivate:
				return types.AccessPrivate
			case m.IsProtected:
				return types.AccessProtected
			}
			return types.AccessPublic
		}
	}
	if instanceType != nil && instanceType.ClassMeta != nil {
		if base, ok := instanceType.ClassMeta.SuperConstructorType.(*types.ObjectType); ok && base.ClassMeta != nil {
			return base.ClassMeta.ConstructorAccess
		}
	}
	return types.AccessPublic
}

// recordClassDeclRange notes where a class body lies in its file.
func (c *Checker) recordClassDeclRange(meta *types.ClassMetadata, body *parser.ClassBody) {
	if meta == nil || body == nil || body.Token == nil {
		return
	}
	meta.DeclFile = c.currentFilePath()
	meta.DeclStart, meta.DeclEnd = body.Token.StartPos, body.EndPos
}

// insideClassDecl reports whether node lies inside the body of the class
// meta describes, in the same file.
func (c *Checker) insideClassDecl(meta *types.ClassMetadata, node parser.Node) bool {
	if meta == nil || meta.DeclEnd == 0 || meta.DeclFile != c.currentFilePath() {
		return false
	}
	tok := leftmostToken(node)
	if tok == nil {
		return false
	}
	return tok.StartPos >= meta.DeclStart && tok.StartPos < meta.DeclEnd
}

// declaredInterface reports whether name is an interface already declared
// in this scope, which a class of that name merges into even when it has no
// members of its own (`interface EventEmitter extends NodeJS.EventEmitter {}`).
func (c *Checker) declaredInterface(name string) bool {
	existing, ok := c.env.ResolveTypeLocal(name)
	if !ok {
		return false
	}
	iface, ok := existing.(*types.ObjectType)
	return ok && iface.ClassMeta == nil && iface.DisplayName == name
}

// defaultGenericInstance is the instance type a bare generic class name
// stands for (`extends Base` with no type arguments): Base instantiated with
// its type parameters' defaults. nil when name is no generic type.
// A parameter without a default is any.
func (c *Checker) defaultGenericInstance(name *parser.Identifier) *types.ObjectType {
	typeSide, found := c.env.ResolveType(name.Value)
	if !found {
		return nil
	}
	g, ok := typeSide.(*types.GenericType)
	if !ok {
		return nil
	}
	inst, _ := c.instantiateGenericType(g, c.defaultTypeArguments(g), nil).(*types.ObjectType)
	return inst
}

// defaultGenericConstructor is the constructor `extends Base` with no type
// arguments names when Base is a generic class, constructor being Base's
// value: that of defaultGenericInstance. nil when Base is no generic class.
func (c *Checker) defaultGenericConstructor(constructor types.Type) *types.ObjectType {
	g, ok := constructor.(*types.GenericType)
	if !ok || g.InstanceType == nil {
		return nil
	}
	ctor, _ := c.instantiateGenericType(g, c.defaultTypeArguments(g), nil).(*types.ObjectType)
	if ctor == nil || len(ctor.ConstructSigs()) == 0 {
		return nil
	}
	return ctor
}

// checkBaseTypeArguments reports the base of instance's class, whose
// constructor calls that of g, when it names g without the type arguments g
// requires. In JavaScript they are any.
// FIXME: tsc reports this for every class. One that calls no super
// constructor is let through, with any for the arguments, as runtime code
// relies on (`class MyAgent extends Agent`).
func (c *Checker) checkBaseTypeArguments(instance *types.ObjectType, g *types.GenericType) {
	base := c.basesWithoutArguments[instance]
	if base == nil {
		return
	}
	delete(c.basesWithoutArguments, instance)
	required := 0
	names := make([]string, len(g.TypeParameters))
	for i, tp := range g.TypeParameters {
		names[i] = tp.Name
		if tp.Default == nil {
			required = i + 1
		}
	}
	if required == 0 || c.inJavaScriptFile() {
		return
	}
	shown := fmt.Sprintf("%s<%s>", strings.TrimSuffix(g.Name, "Constructor"), strings.Join(names, ", "))
	if required < len(names) {
		c.addErrorWithCode(base, errors.TS2707, fmt.Sprintf("Generic type '%s' requires between %d and %d type arguments.", shown, required, len(names)))
		return
	}
	c.addErrorWithCode(base, errors.TS2314, fmt.Sprintf("Generic type '%s' requires %d type argument(s).", shown, required))
}

// defaultTypeArguments are the defaults of g's type parameters, any for one
// without.
func (c *Checker) defaultTypeArguments(g *types.GenericType) []types.Type {
	args := make([]types.Type, len(g.TypeParameters))
	filled := make(map[string]types.Type, len(g.TypeParameters))
	for i, tp := range g.TypeParameters {
		args[i] = types.Any
		if tp.Default != nil {
			// A default may name the parameters before it (<A, B = A>).
			args[i] = c.substituteTypes(tp.Default, filled)
		}
		filled[tp.Name] = args[i]
	}
	return args
}

// classDisplayName is how a class's name prints: a class expression without
// a name (named __AnonymousClass_N internally) is tsc's `(Anonymous class)`.
func classDisplayName(name string) string {
	if strings.HasPrefix(name, "__AnonymousClass_") {
		return "(Anonymous class)"
	}
	return name
}
