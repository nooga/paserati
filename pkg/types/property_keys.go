package types

import (
	"maps"
	"math"

	"github.com/nooga/paserati/pkg/vm"
)

// NoteStringKey records that the own property name, a number's text, was
// written as a string (`{ "200": T }`): keyof gives it as "200" and not, as
// for `{ 200: T }`, as 200.
func (ot *ObjectType) NoteStringKey(name string) {
	if _, numeric := numericKey(name); !numeric || ot.StringKeyNames()[name] {
		return
	}
	keys := maps.Clone(ot.StringKeys)
	if keys == nil {
		keys = map[string]bool{}
	}
	keys[name] = true
	ot.StringKeys = keys
}

// StringKeyNames returns the own names NoteStringKey recorded.
func (ot *ObjectType) StringKeyNames() map[string]bool {
	if ot.lazy != nil {
		ot.Materialize()
	}
	return ot.StringKeys
}

// KeyType is what keyof gives for the property name, own or inherited (tsc's
// getLiteralTypeFromProperty).
func (ot *ObjectType) KeyType(name string) *LiteralType {
	if n, numeric := numericKey(name); numeric && !ot.isStringKey(name, 0) {
		return &LiteralType{Value: vm.Number(n)}
	}
	return &LiteralType{Value: vm.String(name)}
}

func (ot *ObjectType) isStringKey(name string, depth int) bool {
	if ot.StringKeyNames()[name] {
		return true
	}
	if _, own := ot.Props()[name]; own || depth > 32 {
		return false
	}
	for _, base := range ot.Bases() {
		if b, ok := base.(*ObjectType); ok && b.isStringKey(name, depth+1) {
			return true
		}
	}
	return false
}

// numericKey is the number whose property name is name.
func numericKey(name string) (float64, bool) {
	if name == "" || (name[0] < '0' || name[0] > '9') && name[0] != '-' {
		return 0, false
	}
	n := vm.String(name).ToFloat()
	return n, !math.IsNaN(n) && !math.IsInf(n, 0) && vm.NumberValue(n).ToString() == name
}
