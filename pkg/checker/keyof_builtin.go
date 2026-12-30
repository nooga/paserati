package checker

import (
	"slices"
	"strconv"
	"strings"

	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// arrayMutators are the members of Array that ReadonlyArray lacks.
var arrayMutators = []string{"copyWithin", "fill", "pop", "push", "reverse", "shift", "sort", "splice", "unshift"}

// builtinKeyof is keyof an array, a tuple or a primitive: the members of the
// interface it reads its properties from, number where it can be indexed by
// one, and a tuple's positions ("0" | "1").
func (c *Checker) builtinKeyof(t types.Type) types.Type {
	var keys []types.Type
	name := func(s string) { keys = append(keys, &types.LiteralType{Value: vm.String(s)}) }
	readonly := false
	if ro, ok := t.(*types.ReadonlyType); ok {
		readonly, t = true, ro.InnerType
	}
	kind := ""
	switch tt := t.(type) {
	case *types.ArrayType:
		kind = "array"
	case *types.TupleType:
		kind = "array"
		for i := range tt.ElementTypes {
			name(strconv.Itoa(i))
		}
	case *types.LiteralType, *types.TemplateLiteralType, *types.StringMappingType, *types.Primitive:
		switch c.rel.GetWidenedType(t) {
		case types.String:
			kind = "string"
		case types.Number:
			kind = "number"
		case types.Boolean:
			kind = "boolean"
		case types.BigInt:
			kind = "bigint"
		case types.Symbol:
			kind = "symbol"
		}
	}
	proto := c.env.PrimitivePrototypeType(kind)
	if proto == nil {
		return types.Never
	}
	if kind == "array" || kind == "string" {
		keys = append(keys, types.Number)
		name("length")
	}
	for _, n := range proto.PropertyNames() {
		if n == "length" || strings.HasPrefix(n, "@") || strings.HasPrefix(n, "__") || readonly && slices.Contains(arrayMutators, n) {
			continue
		}
		name(n)
	}
	return types.NewUnionType(keys...)
}
