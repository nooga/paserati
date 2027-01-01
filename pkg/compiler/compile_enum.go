package compiler

import (
	"fmt"
	"math"
	"sync/atomic"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/vm"
)

// compiledEnum is the enum object under construction for one scope+name. A
// merged enum (several `enum E {...}` declarations in one scope) keeps adding
// to the same object.
type compiledEnum struct {
	obj    vm.Value
	dict   *vm.DictObject
	consts map[string]*parser.EnumConst // nil entry: computed member
}

type enumRegistryKey struct {
	scope *SymbolTable
	name  string
}

// nestedEnumCount numbers the enums declared below the top level, whose global
// slots are theirs alone.
var nestedEnumCount atomic.Int64

// enumGlobalIndex is the global slot of the enum name in the current scope. An
// enum declared in a function, a block or a namespace body has a slot of its
// own, so that enums of one name in different scopes stay apart.
func (c *Compiler) enumGlobalIndex(name string) uint16 {
	if c.enclosing == nil && c.currentSymbolTable.Outer == nil {
		// The same heap key as a top-level class, function or var
		// (moduleGlobalKey, #103/#106).
		return c.GetOrAssignGlobalIndex(c.moduleGlobalKey(name))
	}
	key := enumRegistryKey{scope: c.currentSymbolTable, name: name}
	if idx, ok := c.nestedEnums[key]; ok {
		return idx
	}
	if c.nestedEnums == nil {
		c.nestedEnums = make(map[enumRegistryKey]uint16)
	}
	idx := c.GetOrAssignGlobalIndex(fmt.Sprintf("enum %d\x00%s", nestedEnumCount.Add(1), name))
	c.nestedEnums[key] = idx
	return idx
}

// predeclareEnums binds the enums declared directly in stmts, before the
// functions around them that may mention them are compiled. It leaves a name
// that the scope already has alone.
func (c *Compiler) predeclareEnums(stmts []parser.Statement) {
	for _, stmt := range stmts {
		expr, ok := stmt.(*parser.ExpressionStatement)
		if !ok {
			continue
		}
		enum, ok := expr.Expression.(*parser.EnumDeclaration)
		if !ok || enum.Name == nil || isAmbientEnum(enum) {
			continue
		}
		if _, bound := c.currentSymbolTable.store[enum.Name.Value]; !bound {
			c.currentSymbolTable.DefineGlobal(enum.Name.Value, c.enumGlobalIndex(enum.Name.Value))
		}
	}
}

// isAmbientEnum reports whether node only says that an enum exists elsewhere.
// A `declare const enum` has its values here, where tsc writes them into each
// use, so it is compiled like any other.
func isAmbientEnum(node *parser.EnumDeclaration) bool {
	return node.Declare && !node.IsConst
}

// compileEnumDeclaration compiles an enum declaration to bytecode.
//
// Constant members are folded at compile time (literals, operators, and
// references to earlier members - tsc's constant evaluator, shared with the
// checker through parser.EvalEnumConst) and written straight into the enum
// object. A computed member (`A = "foo".length`) is evaluated at run time and
// stored together with its reverse mapping, with earlier members visible by
// name inside its initializer.
func (c *Compiler) compileEnumDeclaration(node *parser.EnumDeclaration, hint Register) (Register, errors.PaseratiError) {
	debugPrintf("// [Compiler Enum] Compiling enum declaration '%s'\n", node.Name.Value)
	enumName := node.Name.Value

	if c.enumRegistry == nil {
		c.enumRegistry = make(map[enumRegistryKey]*compiledEnum)
	}
	regKey := enumRegistryKey{scope: c.currentSymbolTable, name: enumName}
	ce := c.enumRegistry[regKey]
	if ce == nil {
		obj := vm.NewDictObject(vm.DefaultObjectPrototype)
		ce = &compiledEnum{obj: obj, dict: obj.AsDictObject(), consts: make(map[string]*parser.EnumConst)}
		c.enumRegistry[regKey] = ce
	}

	// Install the enum object first so run-time initializers can see it.
	enumConstIndex := c.chunk.AddConstant(ce.obj)
	c.emitLoadConstant(hint, enumConstIndex, node.Token.Line)
	globalIdx := c.enumGlobalIndex(enumName)
	c.currentSymbolTable.DefineGlobal(enumName, globalIdx)
	if c.enclosing == nil && c.currentSymbolTable.Outer == nil {
		c.emitDeclareAndSetGlobal(globalIdx, enumName, hint, node.Token.Line)
	} else {
		c.emitSetGlobal(globalIdx, hint, node.Token.Line) // a slot of its own
	}

	nextValue := 0.0
	autoValid := true // false after a computed or string member
	declared := make(map[string]bool, len(node.Members))

	for _, member := range node.Members {
		if member == nil || member.Name == nil {
			continue
		}
		memberName := member.Name.Value
		if _, dup := ce.consts[memberName]; dup {
			continue // duplicate member: reported by the checker; first wins
		}

		resolve := func(qualifier, name string) (parser.EnumConst, bool) {
			if qualifier != "" && qualifier != enumName {
				if other := c.enumRegistry[enumRegistryKey{scope: c.currentSymbolTable, name: qualifier}]; other != nil {
					if v := other.consts[name]; v != nil {
						return *v, true
					}
				}
				return parser.EnumConst{}, false
			}
			if v := ce.consts[name]; v != nil {
				return *v, true
			}
			return parser.EnumConst{}, false
		}

		var constVal *parser.EnumConst
		if member.Value != nil {
			if v, ok := parser.EvalEnumConst(member.Value, resolve); ok {
				constVal = &v
			}
		} else {
			if !autoValid {
				return BadRegister, NewCompileError(member.Name, "enum member must have initializer")
			}
			constVal = &parser.EnumConst{Num: nextValue}
		}

		if constVal != nil {
			ce.consts[memberName] = constVal
			declared[memberName] = true
			if constVal.IsString {
				ce.dict.SetOwn(memberName, vm.String(constVal.Str))
				autoValid = false
			} else {
				ce.dict.SetOwn(memberName, vm.Number(constVal.Num))
				ce.dict.SetOwn(enumReverseKey(constVal.Num), vm.String(memberName))
				nextValue = constVal.Num + 1
				autoValid = true
			}
			continue
		}

		// Computed member: evaluated when the declaration runs.
		if err := c.compileComputedEnumMember(node, ce, member, hint); err != nil {
			return BadRegister, err
		}
		ce.consts[memberName] = nil
		declared[memberName] = true
		autoValid = false
	}

	debugPrintf("// [Compiler Enum] Successfully compiled enum '%s' with %d members\n", enumName, len(node.Members))
	return hint, nil
}

// compileComputedEnumMember emits `E["name"] = <init>; E[E["name"]] = "name"`
// with the members the initializer mentions bound by name.
func (c *Compiler) compileComputedEnumMember(node *parser.EnumDeclaration, ce *compiledEnum, member *parser.EnumMember, enumReg Register) errors.PaseratiError {
	line := node.Token.Line
	memberName := member.Name.Value

	prevTable := c.currentSymbolTable
	c.currentSymbolTable = NewEnclosedSymbolTable(prevTable)
	var temps []Register
	defer func() {
		c.currentSymbolTable = prevTable
		for _, r := range temps {
			c.regAlloc.Free(r)
		}
	}()

	for _, name := range parser.ReferencedIdentifiers(member.Value) {
		v, known := ce.consts[name]
		if !known {
			continue
		}
		reg := c.regAlloc.Alloc()
		temps = append(temps, reg)
		if v != nil {
			if v.IsString {
				c.emitLoadConstant(reg, c.chunk.AddConstant(vm.String(v.Str)), line)
			} else {
				c.emitLoadConstant(reg, c.chunk.AddConstant(vm.Number(v.Num)), line)
			}
		} else {
			c.emitGetProp(reg, enumReg, uint16(c.chunk.AddConstant(vm.String(name))), line)
		}
		c.currentSymbolTable.Define(name, reg)
	}

	valueReg := c.regAlloc.Alloc()
	temps = append(temps, valueReg)
	if _, err := c.compileNode(member.Value, valueReg); err != nil {
		return err
	}
	nameConst := uint16(c.chunk.AddConstant(vm.String(memberName)))
	c.emitSetProp(enumReg, valueReg, nameConst, line)

	// Reverse mapping: E[value] = "name".
	nameReg := c.regAlloc.Alloc()
	temps = append(temps, nameReg)
	c.emitLoadConstant(nameReg, uint16(nameConst), line)
	c.emitOpCode(vm.OpSetIndex, line)
	c.emitByte(byte(enumReg))
	c.emitByte(byte(valueReg))
	c.emitByte(byte(nameReg))
	return nil
}

// enumReverseKey is the property key of a numeric member's reverse mapping.
func enumReverseKey(v float64) string {
	if v == math.Trunc(v) && math.Abs(v) < 1e21 {
		return fmt.Sprintf("%d", int64(v))
	}
	return vm.Number(v).ToString()
}
