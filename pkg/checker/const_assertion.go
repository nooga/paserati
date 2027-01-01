package checker

import (
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// isConstAssertionTarget reports whether a type assertion's target is the
// `const` of `expr as const` / `<const>expr`.
func isConstAssertionTarget(target parser.Expression) bool {
	ident, ok := target.(*parser.Identifier)
	return ok && ident.Value == "const"
}

// isConstAssertion reports whether e is `expr as const` / `<const>expr`.
func isConstAssertion(e parser.Expression) bool {
	ta, ok := e.(*parser.TypeAssertionExpression)
	return ok && isConstAssertionTarget(ta.TargetType)
}

// constAssertionType is the type `expr as const` gives an already-checked
// expression: literals keep their literal types, array literals become
// readonly tuples and object literals get readonly properties, recursively
// (#638). Anything else keeps its computed type. An array that context, the
// contextual type or nil, wants mutable is a mutable tuple.
func (c *Checker) constAssertionType(expr parser.Expression, context types.Type) types.Type {
	computed := expr.GetComputedType()
	if computed == nil {
		computed = types.Any
	}
	switch e := expr.(type) {
	case *parser.StringLiteral:
		return &types.LiteralType{Value: vm.String(e.Value), Regular: true}
	case *parser.NumberLiteral:
		return &types.LiteralType{Value: vm.Number(e.Value), Regular: true}
	case *parser.BooleanLiteral:
		return &types.LiteralType{Value: vm.BooleanValue(e.Value), Regular: true}
	case *parser.PrefixExpression:
		if num, ok := e.Right.(*parser.NumberLiteral); ok && e.Operator == "-" {
			return &types.LiteralType{Value: vm.Number(-num.Value), Regular: true}
		}
	case *parser.TemplateLiteral:
		return c.templateExpressionType(e)
	case *parser.ArrayLiteral:
		elems := make([]types.Type, 0, len(e.Elements))
		for i, el := range e.Elements {
			if _, isSpread := el.(*parser.SpreadElement); isSpread || el == nil {
				return computed
			}
			elems = append(elems, c.constAssertionType(el, elementContext(context, i)))
		}
		tuple := &types.TupleType{ElementTypes: elems}
		if hasMutableArrayLikeMember(context) {
			return tuple
		}
		return types.NewReadonlyType(tuple)
	case *parser.ObjectLiteral:
		obj, ok := computed.(*types.ObjectType)
		if !ok {
			return computed
		}
		out := types.NewObjectType()
		for _, name := range obj.PropertyNames() {
			t := obj.Props()[name]
			out.SetProperty(name, t)
		}
		for name, opt := range obj.OptionalProps() {
			if out.OptionalProps() == nil {
				out.Materialize()
				out.OptionalProperties = map[string]bool{}
			}
			out.OptionalProps()[name] = opt
		}
		out.Materialize()
		out.IndexSignatures = obj.IndexSigs()
		out.Materialize()
		out.CallSignatures = obj.CallSigs()
		for _, prop := range e.Properties {
			var name string
			switch k := prop.Key.(type) {
			case *parser.Identifier:
				name = k.Value
			case *parser.StringLiteral:
				name = k.Value
			default:
				continue
			}
			if _, isFn := prop.Value.(*parser.FunctionLiteral); isFn {
				continue
			}
			if _, isMethod := prop.Value.(*parser.MethodDefinition); isMethod {
				continue
			}
			if _, exists := out.Props()[name]; exists && prop.Value != nil {
				var member types.Type
				if context != nil {
					member, _ = c.contextualMemberType(context, prop.Key)
				}
				out.SetProperty(name, c.constAssertionType(prop.Value, member))
			}
		}
		if out.ReadOnlyProps() == nil {
			out.Materialize()
			out.ReadOnlyProperties = map[string]bool{}
		}
		for name := range out.Props() {
			out.ReadOnlyProps()[name] = true
		}
		return out
	}
	if member, ok := computed.(*types.EnumMemberType); ok {
		return member.AsDeclared()
	}
	return computed
}

// isConstTypeVariable reports whether t is, or is made of, a type parameter
// with the `const` modifier: an expression it types contextually is as if
// written `as const` (tsc's isConstTypeVariable).
// FIXME: mapped types and variadic tuples over one are not looked into.
func isConstTypeVariable(t types.Type, depth int) bool {
	if depth >= 5 {
		return false
	}
	members := func(ts []types.Type) bool {
		for _, m := range ts {
			if isConstTypeVariable(m, depth) {
				return true
			}
		}
		return false
	}
	switch tt := t.(type) {
	case *types.TypeParameterType:
		return tt.Parameter != nil && tt.Parameter.Const
	case *types.UnionType:
		return members(tt.Types)
	case *types.IntersectionType:
		return members(tt.Types)
	case *types.IndexedAccessType:
		return isConstTypeVariable(tt.ObjectType, depth+1)
	}
	return false
}

// inConstContext is the type of the argument arg, already checked as t, for
// the parameter type param to be inferred from: the parts param gives a const
// type variable are typed as by `as const`. An array literal is a readonly
// tuple unless the type variable is constrained to a mutable array.
func (c *Checker) inConstContext(arg parser.Expression, t, param types.Type) types.Type {
	out := c.constContextType(arg, t, param, 0)
	if out != t {
		arg.SetComputedType(out)
	}
	return out
}

func (c *Checker) constContextType(arg parser.Expression, t, param types.Type, depth int) types.Type {
	if param == nil || depth > 4 {
		return t
	}
	if isConstTypeVariable(param, 0) {
		if _, isObject := arg.(*parser.ObjectLiteral); !isObject {
			if _, isArray := arg.(*parser.ArrayLiteral); !isArray && !isLiteralNode(arg) {
				return t
			}
		}
		out := c.constAssertionType(arg, nil)
		if ro, ok := out.(*types.ReadonlyType); ok && hasMutableArrayLikeMember(c.baseConstraint(param, 0)) {
			return ro.InnerType
		}
		return out
	}
	switch e := arg.(type) {
	case *parser.ObjectLiteral:
		target, ok := param.(*types.ObjectType)
		obj, isObj := t.(*types.ObjectType)
		if !ok || !isObj {
			return t
		}
		changed := map[string]types.Type{}
		for _, prop := range e.Properties {
			key, ok := prop.Key.(*parser.Identifier)
			if !ok || prop.Value == nil {
				continue
			}
			have, want := obj.Props()[key.Value], target.Props()[key.Value]
			if have == nil || want == nil {
				continue
			}
			if nt := c.constContextType(prop.Value, have, want, depth+1); nt != have {
				changed[key.Value] = nt
			}
		}
		if len(changed) == 0 {
			return t
		}
		out := cloneObjectTypeWithTypes(obj, func(p types.Type) types.Type { return p })
		for name, nt := range changed {
			out.Props()[name] = nt
		}
		return out
	case *parser.ArrayLiteral:
		if ro, ok := param.(*types.ReadonlyType); ok {
			param = ro.InnerType
		}
		target, ok := param.(*types.ArrayType)
		if !ok || len(e.Elements) == 0 {
			return t
		}
		if _, isArray := t.(*types.ArrayType); !isArray {
			return t
		}
		elems := make([]types.Type, 0, len(e.Elements))
		changed := false
		for _, el := range e.Elements {
			if _, isSpread := el.(*parser.SpreadElement); isSpread || el == nil || el.GetComputedType() == nil {
				return t
			}
			have := el.GetComputedType()
			nt := c.constContextType(el, have, target.ElementType, depth+1)
			changed = changed || nt != have
			elems = append(elems, nt)
		}
		if !changed {
			return t
		}
		return &types.ArrayType{ElementType: types.NewUnionType(elems...)}
	}
	return t
}

// isLiteralNode reports whether e is a literal `as const` can apply to.
func isLiteralNode(e parser.Expression) bool {
	switch n := e.(type) {
	case *parser.StringLiteral, *parser.NumberLiteral, *parser.BooleanLiteral, *parser.TemplateLiteral:
		return true
	case *parser.PrefixExpression:
		_, isNumber := n.Right.(*parser.NumberLiteral)
		return isNumber && n.Operator == "-"
	}
	return false
}
