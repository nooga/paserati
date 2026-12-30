package checker

import "github.com/nooga/paserati/pkg/types"

// settleNoInfer is X for a NoInfer<X> whose X no longer mentions a type
// parameter, and ref itself otherwise: the marker matters only while X may
// still be inferred (tsc's getNoInferType).
func (c *Checker) settleNoInfer(ref *types.GenericTypeAliasForwardReference) types.Type {
	if ref.AliasName != "NoInfer" || len(ref.TypeArguments) != 1 || ref.TypeArguments[0] == nil {
		return ref
	}
	if mentionsParameter(ref.TypeArguments[0]) {
		return ref
	}
	return ref.TypeArguments[0]
}
