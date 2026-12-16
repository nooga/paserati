package checker

import (
	"reflect"

	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// checkUsingInitializers reports a `using` (TS2850) or `await using`
// (TS2851) declaration whose initializer is not disposable: it must have a
// [Symbol.dispose]() method (or [Symbol.asyncDispose]() for `await using`),
// or be null or undefined (tsc's checkVariableLikeDeclaration).
func (c *Checker) checkUsingInitializers(program *parser.Program) {
	if program == nil {
		return
	}
	walkAllNodes(reflect.ValueOf(program), func(n parser.Node) {
		ls, ok := n.(*parser.LetStatement)
		if !ok || !ls.IsUsing {
			return
		}
		for _, d := range ls.Declarations {
			if d == nil || d.Value == nil {
				continue
			}
			if t := d.Value.GetComputedType(); t != nil && !c.isDisposable(t, ls.IsAwaitUsing) {
				if ls.IsAwaitUsing {
					c.addErrorWithCode(d.Value, "TS2851", "The initializer of an 'await using' declaration must be either an object with a '[Symbol.asyncDispose]()' or '[Symbol.dispose]()' method, or be 'null' or 'undefined'.")
				} else {
					c.addErrorWithCode(d.Value, "TS2850", "The initializer of a 'using' declaration must be either an object with a '[Symbol.dispose]()' method, or be 'null' or 'undefined'.")
				}
			}
		}
	})
}

// isDisposable reports whether a `using` initializer of type t is
// acceptable. Only types known not to be are rejected: an object without
// the dispose method, or a primitive.
func (c *Checker) isDisposable(t types.Type, async bool) bool {
	switch tt := types.GetEffectiveType(t).(type) {
	case *types.UnionType:
		for _, m := range tt.Types {
			if !c.isDisposable(m, async) {
				return false
			}
		}
		return true
	case *types.ObjectType:
		if _, ok := tt.EffectiveProperty("@@symbol:dispose"); ok {
			return true
		}
		if _, ok := tt.EffectiveProperty("@@symbol:asyncDispose"); ok && async {
			return true
		}
		return false
	case *types.Primitive:
		switch tt {
		case types.String, types.Number, types.Boolean, types.BigInt, types.Symbol:
			return false
		}
		return true
	case *types.LiteralType:
		return false
	}
	return true
}

// walkAllNodes calls fn on every node reachable from v, function and class
// bodies included.
func walkAllNodes(v reflect.Value, fn func(parser.Node)) {
	for v.Kind() == reflect.Interface {
		if v.IsNil() {
			return
		}
		v = v.Elem()
	}
	if v.Kind() == reflect.Ptr {
		if v.IsNil() {
			return
		}
		if n, ok := v.Interface().(parser.Node); ok {
			fn(n)
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return
	}
	for i := 0; i < v.NumField(); i++ {
		f := v.Field(i)
		if !f.CanInterface() {
			continue
		}
		switch f.Kind() {
		case reflect.Ptr, reflect.Interface:
			if f.IsNil() {
				continue
			}
			if _, ok := f.Interface().(parser.Node); ok {
				walkAllNodes(f, fn)
			} else if f.Kind() == reflect.Ptr && f.Elem().Kind() == reflect.Struct && f.Type().Elem().PkgPath() == nodeInterface.PkgPath() {
				walkAllNodes(f, fn)
			}
		case reflect.Slice:
			for j := 0; j < f.Len(); j++ {
				e := f.Index(j)
				if (e.Kind() == reflect.Ptr || e.Kind() == reflect.Interface) && !e.IsNil() {
					if _, ok := e.Interface().(parser.Node); ok {
						walkAllNodes(e, fn)
					}
				}
			}
		}
	}
}
