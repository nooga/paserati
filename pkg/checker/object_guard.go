package checker

import "github.com/nooga/paserati/pkg/types"

// passesObjectGuard reports whether a union member survives an object guard:
// `typeof x === "object"`, which null passes and functions do not, or
// `x instanceof Object`, the other way around.
func (c *Checker) passesObjectGuard(member types.Type, guard *TypeGuard) bool {
	if member == types.NonPrimitive {
		return true
	}
	if guard.Instanceof {
		return c.isObjectLikeType(member)
	}
	if member == types.Null {
		return true
	}
	if obj, ok := member.(*types.ObjectType); ok && (obj.IsCallable() || obj.IsConstructable()) {
		return false
	}
	return c.isObjectLikeType(member)
}
