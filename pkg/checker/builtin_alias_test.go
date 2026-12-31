package checker

import (
	"reflect"
	"testing"

	"github.com/nooga/paserati/pkg/builtins"
	"github.com/nooga/paserati/pkg/types"
)

// A built-in typing must spell an alias out (types.InstantiateAlias): an
// InstantiatedType whose generic is a union has no members and does not
// narrow, which made every use of Promise.allSettled's results an error.
func TestBuiltinTypingsHoldNoAliasInstances(t *testing.T) {
	env := NewGlobalEnvironment(builtins.GetStandardInitializers())
	seen := map[uintptr]bool{}
	reported := map[string]bool{}
	instances := 0
	var walk func(v reflect.Value, global string)
	walk = func(v reflect.Value, global string) {
		switch v.Kind() {
		case reflect.Interface:
			if !v.IsNil() {
				walk(v.Elem(), global)
			}
		case reflect.Pointer:
			if v.IsNil() || seen[v.Pointer()] {
				return
			}
			seen[v.Pointer()] = true
			if v.Type() == reflect.TypeFor[*types.InstantiatedType]() {
				instances++
				generic := v.Elem().FieldByName("Generic")
				if !generic.IsNil() {
					body, name := generic.Elem().FieldByName("Body"), generic.Elem().FieldByName("Name").String()
					if !body.IsNil() && !reported[name] {
						switch kind := body.Elem().Type(); kind {
						case reflect.TypeFor[*types.ObjectType](), reflect.TypeFor[*types.ConditionalType]():
							// A conditional on a type parameter waits for
							// its argument either way.
						default:
							reported[name] = true
							t.Errorf("%s: holds an instance of %s, an alias of a %s", global, name, kind)
						}
					}
				}
			}
			walk(v.Elem(), global)
		case reflect.Struct:
			for i := range v.NumField() {
				walk(v.Field(i), global)
			}
		case reflect.Slice, reflect.Array:
			for i := range v.Len() {
				walk(v.Index(i), global)
			}
		case reflect.Map:
			for it := v.MapRange(); it.Next(); {
				walk(it.Value(), global)
			}
		}
	}
	for name, info := range env.symbols {
		walk(reflect.ValueOf(info.Type), name)
	}
	for name, typ := range env.typeAliases {
		walk(reflect.ValueOf(typ), name)
	}
	for name, proto := range env.primitivePrototypes {
		walk(reflect.ValueOf(proto), name)
	}
	if instances == 0 {
		t.Fatal("no instances found: the walk does not reach the typings")
	}
}
