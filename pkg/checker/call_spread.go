package checker

import (
	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// effectiveArguments is tsc's getEffectiveCallArguments: a spread of a tuple,
// or of an array literal (which is a tuple there), stands for one argument per
// element, each typed by the element and reported at the spread. A spread of
// unknown length stays as it is. The result is args itself when nothing is
// expanded; the syntax tree keeps the arguments as written.
func (c *Checker) effectiveArguments(args []parser.Expression) []parser.Expression {
	first := spreadArgumentIndex(args)
	if first < 0 {
		return args
	}
	out := append([]parser.Expression(nil), args[:first]...)
	expanded := false
	for _, arg := range args[first:] {
		spread, ok := arg.(*parser.SpreadElement)
		if !ok {
			out = append(out, arg)
			continue
		}
		c.visit(spread.Argument)
		tuple := c.spreadTuple(spread.Argument)
		if tuple == nil {
			out = append(out, arg)
			continue
		}
		expanded = true
		for i, t := range tuple.ElementTypes {
			if t == nil {
				t = types.Any
			}
			if i < len(tuple.OptionalElements) && tuple.OptionalElements[i] && c.strictNullChecks {
				t = types.NewUnionType(t, types.Undefined)
			}
			out = append(out, syntheticArgument(spread, t))
		}
		if tuple.RestElementType != nil {
			rest := restArrayType(tuple.RestElementType)
			out = append(out, &parser.SpreadElement{Token: spread.Token, Argument: syntheticArgument(spread, rest)})
		}
	}
	if !expanded {
		return args
	}
	return out
}

func syntheticArgument(spread *parser.SpreadElement, t types.Type) parser.Expression {
	arg := &parser.ChainBase{Token: spread.Token, Receiver: spread.Argument}
	arg.SetComputedType(t)
	return arg
}

// spreadTuple is the tuple a visited spread operand stands for, or nil.
func (c *Checker) spreadTuple(operand parser.Expression) *types.TupleType {
	t := operand.GetComputedType()
	if cond, ok := t.(*types.ConditionalType); ok {
		// `...p: Parameters<typeof f>` of a hoisted function was resolved
		// before f had its type.
		if check := c.resolveTypeofTypeIfNeeded(cond.CheckType); check != cond.CheckType {
			t = c.evaluateConditionalType(check, cond.ExtendsType, cond.TrueType, cond.FalseType)
		}
	}
	if ro, ok := t.(*types.ReadonlyType); ok {
		t = ro.InnerType
	}
	if tuple, ok := t.(*types.TupleType); ok {
		return tuple
	}
	lit, ok := operand.(*parser.ArrayLiteral)
	if !ok {
		return nil
	}
	tuple := &types.TupleType{}
	for _, el := range lit.Elements {
		if _, nested := el.(*parser.SpreadElement); nested {
			return nil
		}
		var t types.Type = types.Undefined
		if el != nil {
			t = el.GetComputedType()
		}
		if t == nil {
			t = types.Any
		}
		tuple.ElementTypes = append(tuple.ElementTypes, c.rel.GetWidenedType(t))
	}
	return tuple
}

func spreadArgumentIndex(args []parser.Expression) int {
	for i, arg := range args {
		if _, ok := arg.(*parser.SpreadElement); ok {
			return i
		}
	}
	return -1
}

// acceptsArgumentCount is tsc's hasCorrectArity for the effective arguments:
// a spread of unknown length has to start past the required parameters and be
// received by a parameter.
func acceptsArgumentCount(sig *types.Signature, args []parser.Expression) bool {
	variadic := sig.IsVariadic || sig.RestParameterType != nil
	if i := spreadArgumentIndex(args); i >= 0 {
		return i >= requiredParameterCount(sig) && (variadic || i < len(sig.ParameterTypes))
	}
	return len(args) >= requiredParameterCount(sig) && (variadic || len(args) <= len(sig.ParameterTypes))
}

// reportSpreadArity reports TS2556 at the first spread of unknown length when
// none of the signatures takes it there.
func (c *Checker) reportSpreadArity(args []parser.Expression, sigs ...*types.Signature) bool {
	i := spreadArgumentIndex(args)
	if i < 0 {
		return false
	}
	for _, sig := range sigs {
		if acceptsArgumentCount(sig, args) {
			return false
		}
	}
	spread := args[i].(*parser.SpreadElement)
	if t := spread.Argument.GetComputedType(); t != nil && c.isDefinitelyNotIterable(t) {
		c.reportNotIterable(spread.Argument, t)
		return true
	}
	c.addErrorWithCode(spread, errors.TS2556, "A spread argument must either have a tuple type or be passed to a rest parameter.")
	return true
}

// spreadOperandType is the type a spread of t is iterated as: a type
// parameter's is its array constraint, and what a readonly array holds is
// passed one by one (tsc's getMutableArrayOrTupleType).
func spreadOperandType(t types.Type) types.Type {
	t = stripReadonlyArrays(t)
	if tp, ok := t.(*types.TypeParameterType); ok && tp.Parameter != nil {
		if arr, ok := stripReadonlyArrays(tp.Parameter.Constraint).(*types.ArrayType); ok {
			return arr
		}
	}
	return t
}
