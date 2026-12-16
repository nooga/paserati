package parser

import "reflect"

// AssignsArguments reports whether a function body assigns to the bare
// identifier `arguments` (`arguments = v`, `arguments += v`, `arguments++`)
// outside any nested non-arrow function. In sloppy code that assignment
// rebinds the function's own `arguments` binding, so the compiler must give
// it a real variable instead of reading the arguments object each time.
func AssignsArguments(body Node) bool {
	found := false
	seen := map[uintptr]bool{}
	isArguments := func(e Expression) bool {
		id, ok := e.(*Identifier)
		return ok && id != nil && id.Value == "arguments"
	}
	var walk func(v reflect.Value)
	walk = func(v reflect.Value) {
		if found {
			return
		}
		switch v.Kind() {
		case reflect.Interface:
			if !v.IsNil() {
				walk(v.Elem())
			}
		case reflect.Ptr:
			if v.IsNil() || v.Type() == tokenPtrType || v.Type().Elem().PkgPath() != parserPkgPath || seen[v.Pointer()] {
				return
			}
			seen[v.Pointer()] = true
			switch n := v.Interface().(type) {
			case *AssignmentExpression:
				if isArguments(n.Left) {
					found = true
					return
				}
			case *UpdateExpression:
				if isArguments(n.Argument) {
					found = true
					return
				}
			case *Identifier:
				return
			case *FunctionLiteral, *ClassDeclaration, *ClassExpression:
				return
			}
			walk(v.Elem())
		case reflect.Struct:
			for i := 0; i < v.NumField(); i++ {
				if v.Type().Field(i).IsExported() {
					walk(v.Field(i))
				}
			}
		case reflect.Slice:
			for j := 0; j < v.Len(); j++ {
				walk(v.Index(j))
			}
		}
	}
	if !isNilInterface(body) {
		walk(reflect.ValueOf(body))
	}
	return found
}
