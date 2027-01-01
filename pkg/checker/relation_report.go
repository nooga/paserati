package checker

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/lexer"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// This file reports assignability failures the way TypeScript does
// (checkTypeAssignableToAndOptionallyElaborate / elaborateError): an object
// literal, array literal or arrow function that is not assignable is
// reported on the offending property, element or return expression; a fresh
// object literal with a property the target lacks is TS2353; a target with
// required properties the source lacks is TS2741/TS2739/TS2740; a weak target
// (all optional properties) with no property in common is TS2559.

// relHead identifies the head diagnostic of an assignability failure.
type relHead int

const (
	headAssign    relHead = iota // Type 'X' is not assignable to type 'Y' (TS2322)
	headArgument                 // Argument of type 'X' is not assignable to parameter of type 'Y' (TS2345)
	headSatisfies                // Type 'X' does not satisfy the expected type 'Y' (TS1360)
)

// leftmostToken returns the token a node's source text starts with.
func leftmostToken(node parser.Node) *lexer.Token {
	if pe, ok := node.(interface{ ParenStart() *lexer.Token }); ok && !isNilNode(node) {
		if t := pe.ParenStart(); t != nil {
			return t
		}
	}
	switch n := node.(type) {
	case *parser.MemberExpression:
		if n.Object != nil {
			return leftmostToken(n.Object)
		}
	case *parser.OptionalChainingExpression:
		if n.Object != nil {
			return leftmostToken(n.Object)
		}
	case *parser.IndexExpression:
		if n.Left != nil {
			return leftmostToken(n.Left)
		}
	case *parser.CallExpression:
		if n.Function != nil {
			return leftmostToken(n.Function)
		}
	case *parser.InfixExpression:
		if n.Left != nil {
			return leftmostToken(n.Left)
		}
	case *parser.TernaryExpression:
		if n.Condition != nil {
			return leftmostToken(n.Condition)
		}
	case *parser.AssignmentExpression:
		if n.Left != nil {
			return leftmostToken(n.Left)
		}
	case *parser.TypeAssertionExpression:
		if n.Expression != nil {
			return leftmostToken(n.Expression)
		}
	case *parser.NonNullExpression:
		if n.Expression != nil {
			return leftmostToken(n.Expression)
		}
	case *parser.UpdateExpression:
		if !n.Prefix && n.Argument != nil {
			return leftmostToken(n.Argument)
		}
	case *parser.ArrowFunctionLiteral:
		if n.Start != nil {
			return n.Start
		}
		if len(n.Parameters) > 0 && n.Parameters[0] != nil && n.Parameters[0].Token != nil {
			return n.Parameters[0].Token
		}
	case *parser.ExpressionStatement:
		if n.Expression != nil {
			return leftmostToken(n.Expression)
		}
	}
	return parser.GetTokenFromNode(node)
}

// addErrorAtStart records a diagnostic positioned at the start of a node.
func (c *Checker) addErrorAtStart(node parser.Node, code string, message string) {
	token := leftmostToken(node)
	if token == nil {
		token = parser.GetTokenFromNode(node)
	}
	c.addErrorAtPosition(errors.Position{
		Line:     token.Line,
		Column:   token.Column,
		StartPos: token.StartPos,
		EndPos:   token.EndPos,
		Source:   c.source,
	}, code, message)
}

// addErrorAtPosition reports a diagnostic at a place worked out before.
func (c *Checker) addErrorAtPosition(at errors.Position, code string, message string) {
	// Declarations and expressions can be checked in more than one pass; a
	// diagnostic is reported once per position, code and message.
	key := fmt.Sprintf("%d:%s:%s", at.StartPos, code, message)
	if c.reportedRelationDiagnostics == nil {
		c.reportedRelationDiagnostics = make(map[string]bool)
	}
	if c.reportedRelationDiagnostics[key] {
		return
	}
	c.reportedRelationDiagnostics[key] = true
	c.errors = append(c.errors, &errors.TypeError{
		Position:  at,
		Msg:       message,
		ErrorCode: code,
	})
}

// resolveStructural unwraps instantiated generics and mapped types so object
// structure can be inspected.
func (c *Checker) resolveStructural(t types.Type) types.Type {
	for i := 0; i < 8 && t != nil; i++ {
		switch tt := t.(type) {
		case *types.InstantiatedType:
			sub := tt.Substitute()
			if sub == nil || sub == t {
				return t
			}
			t = sub
			continue
		case *types.IndexedAccessType:
			settled := c.settleType(t)
			if settled == nil || settled == t {
				return t
			}
			t = settled
			continue
		case *types.MappedType:
			expanded := c.expandIfMappedType(t)
			if expanded == nil || expanded == t {
				return t
			}
			t = expanded
			continue
		}
		break
	}
	return t
}

// targetObjects lists the object types a literal is being related to: the
// target itself, or the object members of a union/intersection target. It
// returns nil when the target has no inspectable object structure (any,
// primitives, type parameters, ...), in which case no per-property
// diagnostics are produced.
func (c *Checker) targetObjects(target types.Type) []*types.ObjectType {
	if ref, ok := target.(*types.GenericTypeAliasForwardReference); ok {
		if inst := c.instantiateAliasReference(ref); inst != nil {
			target = inst
		}
	}
	target = c.resolveStructural(target)
	switch t := target.(type) {
	case *types.ObjectType:
		return []*types.ObjectType{t}
	case *types.UnionType:
		var out []*types.ObjectType
		for _, m := range t.Types {
			m = c.resolveStructural(m)
			switch mm := m.(type) {
			case *types.ObjectType:
				out = append(out, mm)
			case *types.ArrayType, *types.TupleType, *types.TypeParameterType,
				*types.MappedType, *types.ConditionalType, *types.IndexedAccessType, *types.GenericTypeAliasForwardReference:
				return nil
			case *types.IntersectionType:
				// `{ id } & (A | B)`: its parts' properties are known.
				objs := c.targetObjects(mm)
				if objs == nil {
					return nil
				}
				out = append(out, objs...)
			default:
				if m == types.Any || m == types.Unknown || m == types.NonPrimitive {
					return nil
				}
			}
		}
		return out
	case *types.IntersectionType:
		var out []*types.ObjectType
		for _, m := range t.Types {
			m = c.resolveStructural(m)
			if u, isUnion := m.(*types.UnionType); isUnion {
				objs := c.targetObjects(u)
				if objs == nil {
					return nil
				}
				out = append(out, objs...)
				continue
			}
			if m == types.NonPrimitive {
				continue // `object & T` has T's properties
			}
			mm, ok := m.(*types.ObjectType)
			if !ok {
				return nil
			}
			out = append(out, mm)
		}
		return out
	}
	return nil
}

// objectKnowsProperty reports whether a property name is declared by the
// object type or admitted by one of its index signatures (isKnownProperty).
func objectKnowsProperty(obj *types.ObjectType, name string) bool {
	if _, ok := obj.EffectiveProperty(name); ok {
		return true
	}
	for _, idx := range obj.IndexSigs() {
		if idx == nil {
			continue
		}
		if idx.KeyType == types.String || idx.KeyType == types.Any {
			return true
		}
		if idx.KeyType == types.Number && isNumericPropertyName(name) {
			return true
		}
		if idx.IsMapped {
			return true
		}
	}
	return false
}

// objectPropertyType returns a target object's declared type for a property
// (with undefined added when optional), falling back to an applicable index
// signature.
func (c *Checker) objectPropertyType(obj *types.ObjectType, name string) (types.Type, bool) {
	if pt, ok := obj.EffectiveProperty(name); ok {
		if obj.IsPropertyOptional(name) && c.rel.StrictNullChecks {
			return types.NewUnionType(pt, types.Undefined), true
		}
		return pt, true
	}
	for _, idx := range obj.IndexSigs() {
		if idx == nil {
			continue
		}
		if idx.KeyType == types.String || idx.KeyType == types.Any ||
			(idx.KeyType == types.Number && isNumericPropertyName(name)) {
			return idx.ValueType, true
		}
	}
	return nil, false
}

// targetPropertyType is the type a property takes across all target objects
// (the union of the declarations when several members declare it).
func (c *Checker) targetPropertyType(objs []*types.ObjectType, name string) (types.Type, bool) {
	var found []types.Type
	for _, o := range objs {
		if pt, ok := c.objectPropertyType(o, name); ok {
			found = append(found, pt)
		}
	}
	switch len(found) {
	case 0:
		return nil, false
	case 1:
		return found[0], true
	}
	return types.NewUnionType(found...), true
}

// staticPropertyName returns the statically known name of an object literal key.
func staticPropertyName(key parser.Expression) (string, bool) {
	switch k := key.(type) {
	case *parser.Identifier:
		return k.Value, true
	case *parser.StringLiteral:
		return k.Value, true
	case *parser.NumberLiteral:
		return jsNumberKey(k.Value), true
	}
	return "", false
}

// excessProperty describes the first property of a fresh object literal that
// its target does not declare.
type excessProperty struct {
	node   parser.Node
	name   string
	target types.Type
}

// findExcessProperty implements hasExcessProperties on the literal syntax:
// freshness is a property of the expression, so only literals written in
// place (possibly nested in array literals, parentheses or conditionals) are
// checked.
func (c *Checker) findExcessProperty(expr parser.Expression, target types.Type) *excessProperty {
	switch e := expr.(type) {
	case *parser.ObjectLiteral:
		for _, p := range e.Properties {
			if _, spread := p.Key.(*parser.SpreadElement); spread {
				return nil // spreads make the literal non-fresh
			}
		}
		target = c.discriminatedTarget(e, target)
		objs := c.targetObjects(target)
		if len(objs) == 0 {
			return nil
		}
		for _, o := range objs {
			if o.Instantiates != types.ThisTypeGeneric && len(o.GetEffectiveProperties()) == 0 && len(o.IndexSigs()) == 0 &&
				len(o.CallSigs()) == 0 && len(o.ConstructSigs()) == 0 {
				return nil // {} accepts anything
			}
		}
		for _, p := range e.Properties {
			name, ok := staticPropertyName(p.Key)
			if !ok {
				continue
			}
			known := false
			for _, o := range objs {
				if objectKnowsProperty(o, name) {
					known = true
					break
				}
			}
			if !known {
				return &excessProperty{node: p.Key, name: name, target: target}
			}
		}
		for _, p := range e.Properties {
			name, ok := staticPropertyName(p.Key)
			if !ok || p.Value == nil {
				continue
			}
			if pt, ok := c.targetPropertyType(objs, name); ok {
				if ex := c.findExcessProperty(p.Value, pt); ex != nil {
					return ex
				}
			}
		}
	case *parser.ArrayLiteral:
		for i, el := range e.Elements {
			if _, spread := el.(*parser.SpreadElement); spread {
				continue
			}
			if et := elementTargetType(c.resolveStructural(target), i); et != nil {
				if ex := c.findExcessProperty(el, et); ex != nil {
					return ex
				}
			}
		}
	case *parser.TernaryExpression:
		if ex := c.findExcessProperty(e.Consequence, target); ex != nil {
			return ex
		}
		return c.findExcessProperty(e.Alternative, target)
	}
	return nil
}

// elementTargetType is the type the i-th element of an array literal is
// related to for an array or tuple target.
func elementTargetType(target types.Type, i int) types.Type {
	switch t := target.(type) {
	case *types.ArrayType:
		return t.ElementType
	case *types.TupleType:
		if i < len(t.ElementTypes) {
			return t.ElementTypes[i]
		}
		if t.RestElementType == nil {
			return nil
		}
		return tupleRestElement(t)
	case *types.UnionType:
		var found []types.Type
		for _, m := range t.Types {
			if et := elementTargetType(m, i); et != nil {
				found = append(found, et)
			}
		}
		if len(found) > 0 {
			return types.NewUnionType(found...)
		}
	}
	return nil
}

// assignableToFresh is the assignability relation including the freshness
// rules of object literals written in place.
func (c *Checker) assignableToFresh(expr parser.Expression, source, target types.Type) bool {
	if expr != nil && c.findExcessProperty(expr, target) != nil {
		return false
	}
	return c.isAssignableWithExpansion(source, target)
}

// missingProperties lists the required properties of the target that the
// source lacks (getUnmatchedProperties). ok is false when the target or
// source is not a plain object relation.
func (c *Checker) missingProperties(source, target types.Type) ([]string, bool) {
	if source == types.NonPrimitive {
		source = types.NewObjectType() // the apparent type of `object`
	}
	structural := c.resolveStructural(source)
	srcObj, ok := structural.(*types.ObjectType)
	isArray := isArrayCandidate(structural) || types.IsReadonlyArrayLike(structural)
	if isArray {
		srcObj, ok = types.NewObjectType(), true
	}
	if !ok {
		return nil, false
	}
	tgtObj, ok := c.resolveStructural(target).(*types.ObjectType)
	if !ok {
		return nil, false
	}
	if isArray && types.ArrayHeritage(tgtObj) != nil {
		return nil, false // the elements differ
	}
	// shouldReportUnmatchedPropertyError: a callable source without
	// properties only focuses on the property when the target is callable too.
	// A class always has one, its prototype.
	srcProps := srcObj.GetEffectiveProperties()
	if !srcObj.IsClassConstructor() && (len(srcObj.CallSigs()) > 0 || len(srcObj.ConstructSigs()) > 0) && len(srcProps) == 0 {
		if !((len(tgtObj.CallSigs()) > 0 && len(srcObj.CallSigs()) > 0) ||
			(len(tgtObj.ConstructSigs()) > 0 && len(srcObj.ConstructSigs()) > 0)) {
			return nil, false
		}
	}
	var missing []string
	tgtProps := tgtObj.GetEffectiveProperties()
	for _, name := range orderedEffectiveNames(tgtObj, tgtProps) {
		if tgtObj.IsPropertyOptional(name) || (strings.HasPrefix(name, "#") && tgtObj.IsClassConstructor()) {
			continue
		}
		if _, has := srcProps[name]; !has && c.rel.ObjectMember(name) == nil {
			if isArray && (name == "length" || c.rel.PrototypeMethods("array", name) != nil) {
				continue
			}
			if strings.HasPrefix(name, "__COMPUTED_PROPERTY__") || strings.HasPrefix(name, "@@symbol:") {
				return nil, false // synthetic names of computed keys: no reliable report
			}
			missing = append(missing, name)
		}
	}
	return missing, len(missing) > 0
}

// orderedEffectiveNames lists the keys of props, obj's effective properties,
// in tsc's member order (own members, then inherited ones), any others
// after them sorted: the order tsc reports missing properties in.
func orderedEffectiveNames(obj *types.ObjectType, props map[string]types.Type) []string {
	names := make([]string, 0, len(props))
	seen := make(map[string]bool, len(props))
	for _, n := range obj.MemberOrderNames() {
		if _, ok := props[n]; ok && !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}
	var rest []string
	for n := range props {
		if !seen[n] {
			rest = append(rest, n)
		}
	}
	sort.Strings(rest)
	return append(names, rest...)
}

// reportLeaf reports an assignability failure at a node with the code TypeScript
// would choose for it.
func (c *Checker) reportLeaf(node parser.Node, expr parser.Expression, source, target types.Type, head relHead) {
	shown := c.generalizedSource(source, target)
	if _, isLiteral := expr.(*parser.ObjectLiteral); isLiteral {
		shown = c.widenObjectLiteralForReport(shown, target)
	}
	srcStr, tgtStr := c.getAssignmentErrorTypes(shown, target)

	if expr != nil {
		if ex := c.findExcessProperty(expr, target); ex != nil {
			if _, isJSX := c.jsxAttributes[expr]; isJSX {
				c.addErrorAtStart(ex.node, errors.TS2322, fmt.Sprintf(
					"Type '%s' is not assignable to type '%s'.\n  Property '%s' does not exist on type '%s'.", srcStr, tgtStr, ex.name, tgtStr))
				return
			}
			c.reportExcessProperty(ex, tgtStr)
			return
		}
	}

	if head == headAssign && types.IsReadonlyArrayLike(source) {
		switch target.(type) {
		case *types.ArrayType, *types.TupleType:
			c.addErrorAtStart(node, errors.TS4104, fmt.Sprintf(
				"The type '%s' is 'readonly' and cannot be assigned to the mutable type '%s'.", srcStr, tgtStr))
			return
		}
	}

	names, ok := c.missingProperties(source, target)
	if union, isUnion := c.resolveStructural(target).(*types.UnionType); isUnion && !ok && head == headAssign {
		// What an optional target wants is its one member that is not null or
		// undefined (isRelatedTo).
		if wanted := types.RemoveNullUndefined(union); wanted != nil {
			if names, ok = c.missingProperties(source, wanted); ok {
				_, tgtStr = c.getAssignmentErrorTypes(shown, wanted)
			}
		}
	}
	if object, isObject := source.(*types.ObjectType); head == headAssign && isObject && object.LibName == "Object" && (ok || isArrayCandidate(target)) {
		c.addErrorAtStart(node, errors.TS2696, "The 'Object' type is assignable to very few other types. Did you mean to use the 'any' type instead?")
		return
	}
	_, isJSX := c.jsxAttributes[expr]
	if inter, isInter := target.(*types.IntersectionType); isInter && !ok && isJSX {
		// A JSX element missing a required prop is reported against the
		// props type (the member of `IntrinsicAttributes & P` that has it).
		for _, member := range inter.Types {
			if names, ok = c.missingProperties(source, member); ok {
				_, tgtStr = c.getAssignmentErrorTypes(shown, member)
				break
			}
		}
	}
	if ok {
		if head == headAssign {
			switch {
			case len(names) == 1:
				c.addErrorAtStart(node, errors.TS2741, fmt.Sprintf(
					"Property '%s' is missing in type '%s' but required in type '%s'.", names[0], srcStr, tgtStr))
			case len(names) > 5:
				c.addErrorAtStart(node, errors.TS2740, fmt.Sprintf(
					"Type '%s' is missing the following properties from type '%s': %s, and %d more.",
					srcStr, tgtStr, strings.Join(names[:4], ", "), len(names)-4))
			default:
				c.addErrorAtStart(node, errors.TS2739, fmt.Sprintf(
					"Type '%s' is missing the following properties from type '%s': %s",
					srcStr, tgtStr, strings.Join(names, ", ")))
			}
			return
		}
	}

	if c.reportNothingInCommon(node, source, target, shown) {
		return
	}

	switch head {
	case headArgument:
		c.addErrorAtStart(node, errors.TS2345, fmt.Sprintf(
			"Argument of type '%s' is not assignable to parameter of type '%s'.", srcStr, tgtStr))
	case headSatisfies:
		c.addErrorAtStart(node, errors.TS1360, fmt.Sprintf(
			"Type '%s' does not satisfy the expected type '%s'.", srcStr, tgtStr))
	default:
		c.addErrorAtStart(node, errors.TS2322, fmt.Sprintf(
			"Type '%s' is not assignable to type '%s'.", srcStr, tgtStr))
	}
}

// reportNothingInCommon reports that source, shown as shown, shares no property
// with the weak type target, if that is so.
func (c *Checker) reportNothingInCommon(node parser.Node, source, target, shown types.Type) bool {
	weak, callable := c.lacksCommonProperties(source, target)
	if !weak {
		return false
	}
	if t := types.RemoveNullUndefined(target); t != nil {
		target = t
	}
	srcStr, tgtStr := c.getAssignmentErrorTypes(shown, target)
	if callable {
		c.addErrorAtStart(node, errors.TS2560, fmt.Sprintf(
			"Value of type '%s' has no properties in common with type '%s'. Did you mean to call it?", srcStr, tgtStr))
	} else {
		c.addErrorAtStart(node, errors.TS2559, fmt.Sprintf(
			"Type '%s' has no properties in common with type '%s'.", srcStr, tgtStr))
	}
	return true
}

// reportRestArgument reports that arg, an argument for a rest parameter with
// elements of type element, is not assignable to it.
func (c *Checker) reportRestArgument(arg parser.Expression, given, element types.Type) {
	if _, isSpread := arg.(*parser.SpreadElement); !isSpread {
		c.reportNotAssignable(arg, arg, given, element, headArgument)
		return
	}
	if !c.reportNothingInCommon(arg, given, element, given) {
		c.addErrorWithCode(arg, errors.TS2345, c.argumentNotAssignableMessage(given, element))
	}
}

// discriminatedTarget is target reduced to the members the unit-typed
// properties of an object literal select (tsc's
// discriminateTypeByDiscriminableItems): a property only another member has
// is excess in `{ type: "add", id: 1 }`.
func (c *Checker) discriminatedTarget(e *parser.ObjectLiteral, target types.Type) types.Type {
	union, ok := c.resolveStructural(target).(*types.UnionType)
	if !ok {
		return target
	}
	kept := make([]types.Type, 0, len(union.Types))
	for _, m := range union.Types {
		if _, isPrimitive := m.(*types.Primitive); !isPrimitive && !types.IsUnitType(m) {
			kept = append(kept, m)
		}
	}
	members := len(kept)
	for _, p := range e.Properties {
		name, ok := staticPropertyName(p.Key)
		if !ok || p.Value == nil {
			continue
		}
		value := p.Value.GetComputedType()
		if value == nil || !types.IsUnitType(value) || !types.Discriminates(union, name) {
			continue
		}
		var fitting []types.Type
		matched := false
		for _, m := range kept {
			t, has := c.targetPropertyType(c.targetObjects(m), name)
			switch {
			case !has || t == nil:
				fitting = append(fitting, m) // says nothing of name
			case c.rel.IsAssignable(value, t):
				fitting = append(fitting, m)
				matched = true
			}
		}
		if matched {
			kept = fitting
		}
	}
	if len(kept) == members || len(kept) == 0 {
		return target
	}
	return types.NewUnionType(kept...)
}

// lacksCommonProperties reports whether target is a weak type (all its
// properties are optional) that source shares no property with, which tsc
// reports as such whatever the check; and whether calling source would have
// given a value that fits.
func (c *Checker) lacksCommonProperties(source, target types.Type) (weak, callable bool) {
	target = types.RemoveNullUndefined(target)
	if target == nil {
		return false, false
	}
	tgt, ok := c.weakTarget(target)
	if !ok {
		return false, false
	}
	known := c.rel.GetWidenedType(c.resolveStructural(source))
	if inter, ok := known.(*types.IntersectionType); ok {
		if obj := c.rel.KnownObject(inter); obj != nil {
			known = obj
		}
	}
	switch src := known.(type) {
	case *types.ObjectType:
		if !types.ObjectHasMembers(src) || types.ObjectsShareProperty(src, tgt) {
			return false, false
		}
		for _, sigs := range [][]*types.Signature{src.CallSigs(), src.ConstructSigs()} {
			if len(sigs) > 0 && sigs[0].ReturnType != nil && c.rel.IsAssignable(sigs[0].ReturnType, target) {
				return true, true
			}
		}
		return true, false
	case *types.Primitive:
		switch src {
		case types.String:
			return !c.primitiveSharesMember("string", tgt), false
		case types.Number:
			return !c.primitiveSharesMember("number", tgt), false
		case types.Boolean, types.BigInt, types.Symbol:
			return true, false
		}
	}
	return false, false
}

// weakTarget is the object of the members of t if t is a weak type: an object
// with only optional properties, or an intersection of them.
func (c *Checker) weakTarget(t types.Type) (*types.ObjectType, bool) {
	switch tt := c.resolveStructural(t).(type) {
	case *types.ObjectType:
		return tt, types.IsWeakObject(tt)
	case *types.IntersectionType:
		for _, m := range tt.Types {
			if _, ok := c.weakTarget(m); !ok {
				return nil, false
			}
		}
		return c.structuralObject(tt)
	}
	return nil, false
}

// elaborate descends into an expression that is not assignable and reports
// the failure on the offending property, element or return expression
// (elaborateError). It reports whether any diagnostic was produced.
func (c *Checker) elaborate(expr parser.Expression, source, target types.Type, head relHead) bool {
	target = readAlias(target)
	if c.didYouMeanToCall(source, target) {
		// elaborateDidYouMeanToCallOrConstruct: calling the source would
		// have worked, so the head error is reported on the expression.
		c.reportLeaf(expr, expr, source, target, head)
		return true
	}
	switch e := expr.(type) {
	case *parser.TypeAssertionExpression:
		return isConstAssertion(e) && c.elaborate(e.Expression, source, target, head)
	case *parser.ObjectLiteral:
		objs := c.targetObjects(target)
		if len(objs) == 0 {
			return false
		}
		reported := false
		for _, p := range e.Properties {
			if p.Value == nil {
				continue
			}
			name, ok := staticPropertyName(p.Key)
			if !ok {
				continue
			}
			tp, ok := c.targetPropertyType(objs, name)
			if !ok {
				continue
			}
			sp := p.Value.GetComputedType()
			// An accessor contributes the property's type, not a function.
			md, accessor := p.Value.(*parser.MethodDefinition)
			accessor = accessor && (md.Kind == "getter" || md.Kind == "setter")
			if accessor {
				sp = nil
				if so, ok := source.(*types.ObjectType); ok {
					sp = so.Props()[name]
				}
			}
			if sp == nil || tp == nil {
				continue
			}
			if c.assignableToFresh(p.Value, sp, tp) {
				continue
			}
			reported = true
			if accessor {
				c.reportLeaf(p.Key, p.Key, sp, tp, headAssign)
				continue
			}
			if !c.elaborate(p.Value, sp, tp, headAssign) {
				at := p.Key
				if !takesOnlyArrays(tp) && c.isJSXChild(e, p) {
					at = p.Value
				}
				c.reportLeaf(at, p.Value, sp, tp, headAssign)
			}
		}
		return reported
	case *parser.ArrayLiteral:
		target = contextArray(c.resolveStructural(target))
		reported := false
		for i, el := range e.Elements {
			if _, spread := el.(*parser.SpreadElement); spread || el == nil {
				continue
			}
			if tuple, ok := target.(*types.TupleType); ok && i >= len(tuple.ElementTypes) {
				continue // elaborateElementwise: a rest has no property "2"
			}
			et := elementTargetType(target, i)
			sp := el.GetComputedType()
			if et == nil || sp == nil {
				continue
			}
			if c.assignableToFresh(el, sp, et) {
				continue
			}
			reported = true
			if !c.elaborate(el, sp, et, headAssign) {
				c.reportLeaf(el, el, sp, et, headAssign)
			}
		}
		return reported
	case *parser.ArrowFunctionLiteral:
		if _, isBlock := e.Body.(*parser.BlockStatement); isBlock {
			return false
		}
		for _, p := range e.Parameters {
			if p != nil && p.TypeAnnotation != nil {
				return false
			}
		}
		body, ok := e.Body.(parser.Expression)
		if !ok {
			return false
		}
		srcObj, ok := c.resolveStructural(source).(*types.ObjectType)
		if !ok || len(srcObj.CallSigs()) != 1 {
			return false
		}
		tgtObj, ok := c.resolveStructural(target).(*types.ObjectType)
		if !ok || len(tgtObj.CallSigs()) == 0 {
			return false
		}
		var tgtReturns []types.Type
		for _, s := range tgtObj.CallSigs() {
			if s.ReturnType != nil {
				tgtReturns = append(tgtReturns, s.ReturnType)
			}
		}
		if len(tgtReturns) == 0 || srcObj.CallSigs()[0].ReturnType == nil {
			return false
		}
		srcReturn := srcObj.CallSigs()[0].ReturnType
		tgtReturn := types.NewUnionType(tgtReturns...)
		if tgtReturn == types.Void || tgtReturn == types.Any {
			return false
		}
		if e.IsAsync {
			// The body's value is related inside its promise, so nothing in
			// it is pointed at.
			if c.isAssignableWithExpansion(srcReturn, tgtReturn) {
				return false
			}
			c.reportLeaf(body, nil, srcReturn, tgtReturn, headAssign)
			return true
		}
		if c.assignableToFresh(body, srcReturn, tgtReturn) {
			return false
		}
		if !c.elaborate(body, srcReturn, tgtReturn, headAssign) {
			c.reportLeaf(body, body, srcReturn, tgtReturn, headAssign)
		}
		return true
	case *parser.AssignmentExpression:
		if e.Operator == "=" && e.Value != nil {
			if vt := e.Value.GetComputedType(); vt != nil {
				return c.elaborate(e.Value, vt, target, head)
			}
		}
	}
	return false
}

// reportNotAssignable reports that source is not assignable to target for an
// assignment-like check whose error node is errNode and whose source
// expression is expr (nil when the source is not an expression).
func (c *Checker) reportNotAssignable(errNode parser.Node, expr parser.Expression, source, target types.Type, head relHead) {
	// A `(typeof X)[K]` resolved before X had a type is reported as what it
	// is by now.
	source = c.resolveDeferredTypeofIndex(source, false)
	target = c.resolveDeferredTypeofIndex(target, false)
	if expr != nil && c.elaborate(expr, source, target, head) {
		return
	}
	c.reportLeaf(errNode, expr, source, target, head)
}

// generalizedSource mirrors reportRelationError: a literal source is shown as
// its base type unless the target could itself hold a literal ("1" is not
// assignable to number is reported as 'number', not '1').
func (c *Checker) generalizedSource(source, target types.Type) types.Type {
	if target == types.Never || !isLiteralTypeForReport(source) || c.couldHaveTopLevelSingletonTypes(target, 0) {
		return source
	}
	return c.baseTypeOfLiteralForReport(source)
}

// isLiteralTypeForReport is tsc's isLiteralType: a unit type (a literal, an
// enum member, null or undefined), boolean, or a union of unit types.
func isLiteralTypeForReport(t types.Type) bool {
	switch tt := t.(type) {
	case *types.LiteralType, *types.EnumMemberType:
		return true
	case *types.Primitive:
		return tt == types.Boolean || tt == types.Null || tt == types.Undefined
	case *types.UnionType:
		for _, m := range tt.Types {
			switch m.(type) {
			case *types.LiteralType, *types.EnumMemberType:
				continue
			}
			if m == types.Null || m == types.Undefined || m == types.Boolean {
				continue
			}
			return false
		}
		return true
	}
	return false
}

// baseTypeOfLiteralForReport is tsc's getBaseTypeOfLiteralType: a literal's
// primitive, an enum member's enum, mapped over a union.
func (c *Checker) baseTypeOfLiteralForReport(t types.Type) types.Type {
	switch tt := t.(type) {
	case *types.LiteralType:
		return c.rel.GetWidenedType(tt)
	case *types.EnumMemberType:
		if tt.Parent != nil && len(tt.Parent.Members) > 1 {
			return tt.Parent.UnionOfMembers()
		}
		return tt
	case *types.UnionType:
		members := make([]types.Type, len(tt.Types))
		for i, m := range tt.Types {
			members[i] = c.baseTypeOfLiteralForReport(m)
		}
		return types.NewUnionType(members...)
	}
	return t
}

// couldHaveTopLevelSingletonTypes is tsc's typeCouldHaveTopLevelSingletonTypes:
// whether the target could itself hold a literal, so that a literal source
// is shown as written.
func (c *Checker) couldHaveTopLevelSingletonTypes(t types.Type, depth int) bool {
	if depth > 8 {
		return false
	}
	switch tt := t.(type) {
	case *types.Primitive:
		return tt == types.Null || tt == types.Undefined
	case *types.LiteralType, *types.EnumMemberType, *types.TemplateLiteralType, *types.StringMappingType:
		return true
	case *types.UnionType:
		for _, m := range tt.Types {
			if c.couldHaveTopLevelSingletonTypes(m, depth+1) {
				return true
			}
		}
		return false
	case *types.IntersectionType:
		for _, m := range tt.Types {
			if c.couldHaveTopLevelSingletonTypes(m, depth+1) {
				return true
			}
		}
		return false
	case *types.TypeParameterType:
		if tt.Parameter != nil && tt.Parameter.Constraint != nil && tt.Parameter.Constraint != types.Any && tt.Parameter.Constraint != types.Unknown {
			return c.couldHaveTopLevelSingletonTypes(tt.Parameter.Constraint, depth+1)
		}
		return false
	case *types.ObjectType, *types.ArrayType, *types.TupleType:
		return false
	}
	if r := c.resolveStructural(t); r != nil && r != t {
		return c.couldHaveTopLevelSingletonTypes(r, depth+1)
	}
	return false
}

// argumentNotAssignableMessage is TS2345's message, with the argument type
// generalized as reportRelationError does.
func (c *Checker) argumentNotAssignableMessage(arg, param types.Type) string {
	return fmt.Sprintf("Argument of type '%s' is not assignable to parameter of type '%s'.",
		c.generalizedSource(arg, param).String(), param.String())
}

// didYouMeanToCall reports whether the source is a callable whose call result
// (or construct result) would be assignable to the target even though the
// source itself is not.
func (c *Checker) didYouMeanToCall(source, target types.Type) bool {
	srcObj, ok := c.resolveStructural(source).(*types.ObjectType)
	if !ok || (len(srcObj.CallSigs()) == 0 && len(srcObj.ConstructSigs()) == 0) {
		return false
	}
	if c.isAssignableWithExpansion(source, target) {
		return false
	}
	for _, sigs := range [][]*types.Signature{srcObj.ConstructSigs(), srcObj.CallSigs()} {
		for _, sig := range sigs {
			if sig.ReturnType == nil || sig.ReturnType == types.Any || sig.ReturnType == types.Never {
				continue
			}
			if c.isAssignableWithExpansion(sig.ReturnType, target) {
				return true
			}
		}
	}
	return false
}

// reportExcessProperty reports ex, a property its target, printed as text,
// lacks: TS2561 when it is close to the name of one that target has.
func (c *Checker) reportExcessProperty(ex *excessProperty, text string) {
	if _, isIdent := ex.node.(*parser.Identifier); isIdent {
		objs := c.targetObjects(ex.target)
		_, isUnion := c.resolveStructural(ex.target).(*types.UnionType)
		var names []string
		for _, obj := range objs {
			for _, name := range c.memberNames(obj) {
				// The properties of a union are those all of its members have.
				if !isUnion || !slices.ContainsFunc(objs, func(o *types.ObjectType) bool { return !objectKnowsProperty(o, name) }) {
					names = append(names, name)
				}
			}
		}
		if suggestion := getSpellingSuggestion(ex.name, names); suggestion != "" {
			c.addErrorAtStart(ex.node, errors.TS2561, fmt.Sprintf(
				"Object literal may only specify known properties, but '%s' does not exist in type '%s'. Did you mean to write '%s'?", ex.name, text, suggestion))
			return
		}
	}
	c.addErrorAtStart(ex.node, errors.TS2353, fmt.Sprintf(
		"Object literal may only specify known properties, and '%s' does not exist in type '%s'.", ex.name, text))
}

// checkDestructuringExcess reports TS2353 for a property of a fresh object
// literal that the object binding/assignment pattern it is destructured into
// does not mention (the pattern's implied type is the target of the literal).
func (c *Checker) checkDestructuringExcess(props []*parser.DestructuringProperty, hasRest bool, value parser.Expression) {
	lit, ok := value.(*parser.ObjectLiteral)
	if !ok || hasRest || len(props) == 0 {
		return
	}
	known := make(map[string]bool, len(props))
	var parts []string
	for _, p := range props {
		if p == nil {
			continue
		}
		name, ok := staticPropertyName(p.Key)
		if !ok {
			return // computed pattern keys: the implied type is not closed
		}
		known[name] = true
		parts = append(parts, name+": any")
	}
	for _, lp := range lit.Properties {
		if _, spread := lp.Key.(*parser.SpreadElement); spread {
			return
		}
	}
	for _, lp := range lit.Properties {
		name, ok := staticPropertyName(lp.Key)
		if !ok || known[name] {
			continue
		}
		c.addErrorAtStart(lp.Key, errors.TS2353, fmt.Sprintf(
			"Object literal may only specify known properties, and '%s' does not exist in type '{ %s; }'.",
			name, strings.Join(parts, "; ")))
		return
	}
}

// widenObjectLiteralForReport is the type an object literal prints as in a
// diagnostic: its members widened (`{ name: string }`), except members whose
// target counterpart is a literal type, which the literal's own contextual
// type keeps.
func (c *Checker) widenObjectLiteralForReport(source, target types.Type) types.Type {
	srcObj, ok := source.(*types.ObjectType)
	if !ok || srcObj.IsCallable() || srcObj.ClassMeta != nil {
		return source
	}
	tgtObj, _ := c.resolveStructural(target).(*types.ObjectType)
	widened := c.rel.DeeplyWidenType(srcObj)
	wObj, ok := widened.(*types.ObjectType)
	if !ok || tgtObj == nil {
		return widened
	}
	tgtProps := tgtObj.GetEffectiveProperties()
	for name, orig := range srcObj.Props() {
		if want, has := tgtProps[name]; has && containsLiteralType(want) {
			wObj.Props()[name] = orig
		}
	}
	return wObj
}

func containsLiteralType(t types.Type) bool {
	switch tt := t.(type) {
	case *types.LiteralType, *types.EnumMemberType:
		return true
	case *types.UnionType:
		for _, m := range tt.Types {
			if containsLiteralType(m) {
				return true
			}
		}
	}
	return false
}
