package types

import (
	"fmt"
	"os"
)

// Debug flag for property type resolution
const propsDebug = false

func propsDebugPrintf(format string, args ...interface{}) {
	if propsDebug {
		fmt.Fprintf(os.Stderr, "[PROPS DEBUG] "+format, args...)
	}
}

// --- Property Type Access ---

// GetMethodType is a function type for resolving prototype methods
// This type is used to decouple the types package from builtins
type GetMethodType func(objectType string, methodName string) Type

// GetPropertyType returns the type of a property access on the given type
// isOptionalChaining determines whether to be permissive about missing properties
func (r *Relation) GetPropertyType(objectType Type, propertyName string, isOptionalChaining bool) Type {
	// Widen the object type for checks
	widenedObjectType := r.GetWidenedType(objectType)
	if propsDebug {
		propsDebugPrintf("GetPropertyType: objectType=%T (%s), propertyName=%s, widened=%T (%s)\n",
			objectType, objectType.String(), propertyName, widenedObjectType, widenedObjectType.String())
	}

	if widenedObjectType == Any {
		return Any // Property access on 'any' results in 'any'
	} else if widenedObjectType == Null || widenedObjectType == Undefined {
		return Undefined
	} else if widenedObjectType == String {
		if propertyName == "length" {
			return Number // string.length is number
		} else {
			// Check prototype registry for String methods
			if r.PrototypeMethods != nil {
				if methodType := r.PrototypeMethods("string", propertyName); methodType != nil {
					return methodType
				}
			}

			if !isOptionalChaining {
				// Only add error for regular member access, not optional chaining
				// Note: We can't add error here since we don't have the node, but that's ok for union handling
			}
			return Never
		}
	} else if widenedObjectType == Number {
		if r.PrototypeMethods != nil {
			if methodType := r.PrototypeMethods("number", propertyName); methodType != nil {
				return methodType
			}
		}
		return Never
	} else if widenedObjectType == Boolean {
		if r.PrototypeMethods != nil {
			if methodType := r.PrototypeMethods("boolean", propertyName); methodType != nil {
				return methodType
			}
		}
		return Never
	} else if widenedObjectType == Symbol {
		if r.PrototypeMethods != nil {
			if methodType := r.PrototypeMethods("symbol", propertyName); methodType != nil {
				return methodType
			}
		}
		return Never
	} else if widenedObjectType == BigInt {
		if r.PrototypeMethods != nil {
			if methodType := r.PrototypeMethods("bigint", propertyName); methodType != nil {
				return methodType
			}
		}
		return Never
	} else {
		// Use a type switch for struct-based types
		switch obj := widenedObjectType.(type) {
		case *ArrayType:
			if propertyName == "length" {
				return Number // Array.length is number
			} else {
				// Check prototype registry for Array methods
				if r.PrototypeMethods != nil {
					if methodType := r.PrototypeMethods("array", propertyName); methodType != nil {
						return methodType
					}
				}
				return Never
			}
		case *ObjectType:
			// Look for the property in the object's fields, inherited ones
			// (a class's base members) included
			fieldType, exists := obj.EffectiveProperty(propertyName)
			if exists {
				// Property found
				if fieldType == nil { // Should ideally not happen if checker populates correctly
					return Never
				} else {
					return fieldType
				}
			} else {
				// Property not found in object's own properties, check Object.prototype
				if r.PrototypeMethods != nil {
					if prototypeMethodType := r.PrototypeMethods("object", propertyName); prototypeMethodType != nil {
						return prototypeMethodType
					}
				}

				for _, indexSig := range obj.IndexSigs() {
					if indexSig.KeyType == String || indexSig.KeyType == Any {
						if indexSig.ValueType == nil {
							return Any
						}
						return indexSig.ValueType
					}
				}

				// Property not found
				if isOptionalChaining {
					return Undefined
				} else {
					return Never
				}
			}
		// Legacy FunctionType and CallableType cases removed - use ObjectType with CallSignatures instead
		case *IntersectionType:
			// Handle property access on intersection types
			return r.GetPropertyTypeFromIntersection(obj, propertyName)
		case *UnionType:
			// A union member of an intersection ((A | B) & C, which tsc
			// normalizes to (A & C) | (B & C)): the property exists when
			// every member has it.
			parts := make([]Type, 0, len(obj.Types))
			for _, member := range obj.Types {
				propType := r.GetPropertyType(member, propertyName, isOptionalChaining)
				if propType == Never {
					return Never
				}
				parts = append(parts, propType)
			}
			return NewUnionType(parts...)
		case *InstantiatedType:
			// Handle property access on instantiated generic types (e.g., Iterator<number>)
			// Substitute the type parameters and recursively get the property
			substituted := obj.Substitute()
			return r.GetPropertyType(substituted, propertyName, isOptionalChaining)
		case *GenericTypeAliasForwardReference:
			// A generic nothing declared (a lib interface Paserati does not
			// model, such as AsyncIterator): member access reads it as any.
			return Any
		default:
			// This covers cases where widenedObjectType was not String, Any, ArrayType, ObjectType, etc.
			return Never
		}
	}
}

// GetPropertyTypeFromIntersection returns the type of a property accessed on an intersection type.
// The property exists if it exists on ANY of the constituent types.
// The resulting type is the intersection of the property types from all types that have it.
func (r *Relation) GetPropertyTypeFromIntersection(intersection *IntersectionType, propertyName string) Type {
	var resultTypes []Type
	var optional []bool
	someOptional, someRequired := false, false

	for _, member := range intersection.Types {
		if r.WithThis != nil {
			// `this` in a member's part is the whole intersection.
			member = r.WithThis(member, intersection, propertyName)
		}
		propType := r.GetPropertyType(member, propertyName, false)
		if propType != Never {
			// Property exists on this member - collect its type
			resultTypes = append(resultTypes, propType)
			obj, isObj := member.(*ObjectType)
			opt := isObj && obj.OptionalProps()[propertyName]
			optional = append(optional, opt)
			someOptional = someOptional || opt
			someRequired = someRequired || !opt
		}
		// If property doesn't exist on this member, that's okay for intersections
	}
	// An optional member reads as T | undefined: where optionality differs,
	// the required side decides whether undefined survives the intersection.
	if r.StrictNullChecks && someOptional && someRequired {
		for i, opt := range optional {
			if opt {
				resultTypes[i] = NewUnionType(resultTypes[i], Undefined)
			}
		}
	}

	if len(resultTypes) == 0 {
		// Property doesn't exist on any member
		return Never
	}

	// If only one member has the property, return that type
	if len(resultTypes) == 1 {
		return resultTypes[0]
	}

	// Check if all types are the same
	firstType := resultTypes[0]
	allSame := true
	for _, t := range resultTypes[1:] {
		if !firstType.Equals(t) {
			allSame = false
			break
		}
	}

	if allSame {
		return firstType
	}

	// Create intersection of property types from all members that have it
	return NewIntersectionType(resultTypes...)
}

// --- Intersection Type Helpers ---

// SimplifyIntersectionWithObjects attempts to merge object types in an intersection.
// This is one of the most complex parts of intersection type handling.
func SimplifyIntersectionWithObjects(intersection *IntersectionType) Type {
	var objectTypes []*ObjectType
	var otherTypes []Type

	// Separate object types from other types
	for _, member := range intersection.Types {
		if objType, isObj := member.(*ObjectType); isObj {
			objectTypes = append(objectTypes, objType)
		} else {
			otherTypes = append(otherTypes, member)
		}
	}

	// If we have object types, merge them
	if len(objectTypes) > 0 {
		mergedObject := MergeObjectTypes(objectTypes)
		if mergedObject != nil {
			if len(otherTypes) == 0 {
				// Only object types - return the merged object
				return mergedObject
			} else {
				// Add the merged object back to other types
				allTypes := append(otherTypes, mergedObject)
				return NewIntersectionType(allTypes...)
			}
		}
	}

	// No simplification possible, return original intersection
	return intersection
}

// MergeObjectTypes merges multiple object types into a single object type.
// This handles property conflicts and optional properties.
func MergeObjectTypes(objectTypes []*ObjectType) *ObjectType {
	if len(objectTypes) == 0 {
		return nil
	}

	if len(objectTypes) == 1 {
		return objectTypes[0]
	}

	// Merge all properties
	mergedProperties := make(map[string]Type)
	mergedOptional := make(map[string]bool)

	for _, objType := range objectTypes {
		for propName, propType := range objType.Props() {
			if existingType, exists := mergedProperties[propName]; exists {
				// Property exists in multiple objects - intersect the types
				mergedProperties[propName] = NewIntersectionType(existingType, propType)
			} else {
				mergedProperties[propName] = propType
			}

			// Property is optional only if it's optional in ALL objects that have it
			isOptionalInThis := objType.OptionalProps() != nil && objType.OptionalProps()[propName]
			if !isOptionalInThis {
				// Property is required in this object, so it's required in the intersection
				mergedOptional[propName] = false
			} else if _, alreadySet := mergedOptional[propName]; !alreadySet {
				// First time seeing this property, and it's optional
				mergedOptional[propName] = true
			}
		}
	}

	return &ObjectType{
		Properties:         mergedProperties,
		OptionalProperties: mergedOptional,
	}
}

// ObjectTypeIsCallable checks if an object type has call signatures
func ObjectTypeIsCallable(objType *ObjectType) bool {
	// For now, this is a placeholder - will be implemented in the unified type system
	return false
}
