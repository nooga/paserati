package checker

import "github.com/nooga/paserati/pkg/parser"

// optionalParamFlags tells which parameters of a function a call may omit:
// those written optional or with a default value, and in a JavaScript file
// every parameter of an untyped function (tsc's IsUntypedSignatureInJSFile,
// whose minimum argument count is 0). contextual says whether a contextual
// signature types the function, which makes it typed.
func (c *Checker) optionalParamFlags(params []*parser.Parameter, contextual bool) []bool {
	untyped := c.jsSource && !contextual && untypedJSParameters(params)
	flags := make([]bool, len(params))
	for i, param := range params {
		flags[i] = untyped || param.Optional || param.DefaultValue != nil
	}
	return flags
}

// untypedJSParameters reports whether no parameter has a type: neither
// written, nor from a `@type` or `@param` tag. A `@param` tag makes the
// function typed even when it gives no type or names no parameter.
func untypedJSParameters(params []*parser.Parameter) bool {
	for _, param := range params {
		if param.TypeAnnotation != nil || param.JSDocParamTags || param.IsThis {
			return false
		}
	}
	return true
}
