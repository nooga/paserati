package checker

import (
	"slices"

	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// A parameter that has a default value and neither a written nor a contextual
// type has the widened type of the default (tsc's
// getWidenedTypeForVariableLikeDeclaration). A default may use the parameters
// before it, and in a function that is hoisted, or a member of a class, names
// declared further down: such a signature is completed once they are known.

// defaultedParameter reports whether p takes its type from its default.
func defaultedParameter(p *parser.Parameter) bool {
	return p != nil && !p.IsThis && p.TypeAnnotation == nil && p.DefaultValue != nil
}

// defaultScope types the parameters of one function from their defaults.
type defaultScope struct {
	c      *Checker
	env    *Environment // where the defaults are checked; has the parameters so far
	needed bool         // a default reads names: env is used
	late   bool         // names may be missing: leave defaults that read some
	this   types.Type   // the written type of `this`
	// waiting is set when a parameter was left any for a name that is not
	// known yet.
	waiting bool
}

// newDefaultScope returns the scope for the defaults of params, in a function
// declared in env.
func (c *Checker) newDefaultScope(env *Environment, params []*parser.Parameter, late bool) *defaultScope {
	s := &defaultScope{c: c, late: late}
	s.needed = slices.ContainsFunc(params, func(p *parser.Parameter) bool {
		return defaultedParameter(p) && c.literalDefaultType(p) == nil
	})
	if s.needed {
		s.env = NewEnclosedEnvironment(env)
	}
	return s
}

// typeOf is the type p, for which defaultedParameter holds, takes from its
// default. Errors in the default are reported when the function is checked.
func (s *defaultScope) typeOf(p *parser.Parameter) types.Type {
	c := s.c
	if t := c.literalDefaultType(p); t != nil {
		return t
	}
	if s.late && readsNames(p.DefaultValue) {
		s.waiting = true
		return types.Any
	}
	var t types.Type
	s.check(func() {
		c.visitParameterDefault(p, nil)
		t = c.defaultType(p)
	})
	if t == nil {
		return types.Any
	}
	return t
}

// contextualTypeOf is the type of p, which has a default and the contextual
// type expected: that one, unless the default's own type is a wider one (the
// body of `(a = num) => {}` may be given more than an `(a: 1 | 2) => void` is).
func (s *defaultScope) contextualTypeOf(p *parser.Parameter, expected types.Type) types.Type {
	c := s.c
	if expected == types.Any {
		return expected
	}
	if mentionsOneOf(expected, c.inferringParams) {
		// The call has yet to infer it, and not from the default.
		if pattern, ok := p.SourcePattern.(*parser.ObjectParameterPattern); ok {
			return s.patternType(pattern)
		}
		return expected
	}
	if expected == types.Unknown {
		if pattern, ok := p.SourcePattern.(*parser.ObjectParameterPattern); ok {
			return s.patternType(pattern)
		}
		return expected
	}
	t := expected
	if s.env == nil {
		s.env = NewEnclosedEnvironment(c.env)
	}
	s.check(func() {
		c.visitParameterDefault(p, expected)
		given := p.DefaultValue.GetComputedType()
		if given == nil || c.assignableToFresh(p.DefaultValue, given, expected) {
			return
		}
		if widened := c.defaultType(p); widened != nil && c.isAssignableWithExpansion(expected, widened) {
			t = widened
		}
	})
	return t
}

// patternType is the type an object pattern alone gives its parameter.
func (s *defaultScope) patternType(pattern *parser.ObjectParameterPattern) types.Type {
	obj := types.NewObjectType()
	s.check(func() {
		for _, prop := range pattern.Properties {
			name, ok := literalPatternKey(prop.Key)
			if !ok {
				continue
			}
			if prop.Default == nil {
				obj.WithProperty(name, types.Any)
				continue
			}
			obj.WithProperty(name, s.c.elementDefaultType(prop.Target, prop.Default))
			obj.OptionalProps()[name] = true
		}
	})
	return obj
}

// check runs visit, which checks a default, where the defaults are evaluated.
func (s *defaultScope) check(visit func()) {
	c := s.c
	this := c.currentThisType
	if s.this != nil {
		c.currentThisType = s.this
	}
	defer func() { c.currentThisType = this }()
	savedEnv, savedLater, savedEager := c.env, c.usedLaterValue, c.eagerPendingInits
	c.env, c.usedLaterValue, c.eagerPendingInits = s.env, false, true
	c.deferredContextDepth++ // a default runs when the function is called
	c.speculate(visit)
	c.deferredContextDepth--
	s.waiting = s.waiting || c.usedLaterValue
	c.env, c.usedLaterValue, c.eagerPendingInits = savedEnv, savedLater || c.usedLaterValue, savedEager
}

// define makes p, of type t, known to the defaults after it.
func (s *defaultScope) define(p *parser.Parameter, t types.Type) {
	if p != nil && p.IsThis && p.TypeAnnotation != nil {
		s.this = t
	}
	if !s.needed || p == nil || p.IsThis || p.Name == nil {
		return
	}
	saved := s.c.env
	s.c.env = s.env
	s.env.Define(p.Name.Value, s.c.parameterBindingType(p, t), false)
	s.c.speculate(func() { s.c.bindPatternParameter(p) })
	s.c.env = saved
}

// bindPatternParameter declares in the current scope the names a destructured
// parameter binds, for the defaults after it: the function's body declares
// them again.
func (c *Checker) bindPatternParameter(p *parser.Parameter) {
	if p == nil || p.SourcePattern == nil || p.Name == nil {
		return
	}
	source := &parser.Identifier{Token: p.Name.Token, Value: p.Name.Value}
	switch pattern := p.SourcePattern.(type) {
	case *parser.ArrayParameterPattern:
		c.visit(&parser.ArrayDestructuringDeclaration{Token: pattern.Token, Elements: pattern.Elements, TypeAnnotation: p.TypeAnnotation, Value: source})
	case *parser.ObjectParameterPattern:
		c.visit(&parser.ObjectDestructuringDeclaration{Token: pattern.Token, Properties: pattern.Properties, RestProperty: pattern.RestProperty, TypeAnnotation: p.TypeAnnotation, Value: source})
	}
}

// readsNames reports whether checking e looks up a name or `this`.
func readsNames(e parser.Node) bool {
	found := false
	forEachDescendant(e, func(n parser.Node) {
		switch n.(type) {
		case *parser.Identifier, *parser.ThisExpression, *parser.SuperExpression, *parser.FunctionLiteral,
			*parser.ArrowFunctionLiteral, *parser.ShorthandMethod, *parser.ClassExpression, *parser.TypeAssertionExpression:
			found = true
		}
	})
	return found
}

// literalDefaultType is the type of a default that is a plain literal, which
// takes no checking; nil for others.
func (c *Checker) literalDefaultType(p *parser.Parameter) types.Type {
	if p.SourcePattern != nil {
		return nil
	}
	value := p.DefaultValue
	if minus, ok := value.(*parser.PrefixExpression); ok && minus.Operator == "-" {
		if _, number := minus.Right.(*parser.NumberLiteral); number {
			return types.Number
		}
	}
	switch value.(type) {
	case *parser.NumberLiteral:
		return types.Number
	case *parser.StringLiteral:
		return types.String
	case *parser.BooleanLiteral:
		return types.Boolean
	case *parser.NullLiteral:
		return c.rel.GetWidenedType(types.Null)
	}
	if isEmptyArrayLiteral(value) {
		return c.emptyArrayDefault()
	}
	return nil
}

// emptyArrayDefault is the type of a parameter whose default is `[]`: nothing
// is ever added to it, unlike to a variable.
func (c *Checker) emptyArrayDefault() types.Type {
	if c.strictNullChecks && !c.inJavaScriptFile() {
		return &types.ArrayType{ElementType: types.Never}
	}
	return &types.ArrayType{ElementType: types.Any}
}

// defaultIsImplicitAny reports whether p, which has no written type, is any for
// all its default tells, or any[] if array is set.
func (c *Checker) defaultIsImplicitAny(p *parser.Parameter) (implicit, array bool) {
	switch value := p.DefaultValue.(type) {
	case nil:
		return true, false
	case *parser.NullLiteral, *parser.UndefinedLiteral:
		return !c.strictNullChecks, false
	case *parser.Identifier:
		return !c.strictNullChecks && value.Value == "undefined", false
	}
	if isEmptyArrayLiteral(p.DefaultValue) && (!c.strictNullChecks || c.inJavaScriptFile()) {
		return true, true
	}
	return false, false
}

// visitParameterDefault checks the default of p, whose contextual type is
// expected: nil if it has none.
func (c *Checker) visitParameterDefault(p *parser.Parameter, expected types.Type) {
	if expected != nil && expected != types.Any {
		c.visitWithContext(p.DefaultValue, &ContextualType{ExpectedType: expected, IsContextual: true})
		return
	}
	c.visit(p.DefaultValue)
}

// defaultType is the type p takes from its default, which has been checked.
func (c *Checker) defaultType(p *parser.Parameter) types.Type {
	computed := p.DefaultValue.GetComputedType()
	if computed == nil {
		return nil
	}
	switch pattern := p.SourcePattern.(type) {
	case *parser.ObjectParameterPattern:
		if lit, ok := p.DefaultValue.(*parser.ObjectLiteral); ok {
			if obj, ok := computed.(*types.ObjectType); ok {
				return c.padObjectDefault(c.rel.DeeplyWidenType(obj), lit, pattern)
			}
		}
	case *parser.ArrayParameterPattern:
		if lit, ok := p.DefaultValue.(*parser.ArrayLiteral); ok {
			if t := c.tupleDefault(lit, pattern); t != nil {
				return t
			}
		}
	}
	return c.widenedDefault(p.DefaultValue, computed)
}

// widenedDefault widens the type of an initializer as that of a mutable
// variable.
func (c *Checker) widenedDefault(value parser.Expression, t types.Type) types.Type {
	if arr, ok := t.(*types.ArrayType); ok && arr.ElementType == types.Unknown && isEmptyArrayLiteral(value) {
		return c.emptyArrayDefault()
	}
	if t == types.Null || t == types.Undefined {
		return c.rel.GetWidenedType(t)
	}
	if isConstAssertion(value) {
		return t
	}
	if lit, ok := t.(*types.LiteralType); ok {
		if c.literalWidens(value, lit) {
			return c.rel.GetWidenedType(t)
		}
		return t
	}
	if isWideningInitializer(value) {
		t = c.widenConditionalLiterals(value, c.rel.DeeplyWidenType(t))
	}
	t = types.WidenEnumMember(c.widenCallLiterals(value, t))
	return t
}

// patternOf is the parameter pattern a binding element's target is, nil for a
// name.
func patternOf(target parser.Expression) parser.Expression {
	switch t := target.(type) {
	case *parser.ObjectParameterPattern, *parser.ArrayParameterPattern:
		return t
	case *parser.ObjectLiteral:
		// The parser writes a pattern nested in another as a literal.
		pattern := &parser.ObjectParameterPattern{Token: t.Token}
		for _, prop := range t.Properties {
			if prop == nil {
				continue
			}
			el := &parser.DestructuringProperty{Key: prop.Key, Target: prop.Value}
			if assign, ok := prop.Value.(*parser.AssignmentExpression); ok {
				el.Target, el.Default = assign.Left, assign.Value
			}
			pattern.Properties = append(pattern.Properties, el)
		}
		return pattern
	}
	return nil
}

// padObjectDefault is t, the type of the object literal a pattern parameter
// defaults to, with the properties the pattern has a default for and the
// literal lacks: `({ a = 1 } = {})` takes an `{ a?: number }`.
func (c *Checker) padObjectDefault(t types.Type, lit *parser.ObjectLiteral, pattern *parser.ObjectParameterPattern) types.Type {
	obj, ok := t.(*types.ObjectType)
	if !ok {
		return t
	}
	padded := obj
	for _, prop := range pattern.Properties {
		if prop == nil {
			continue
		}
		name, ok := literalPatternKey(prop.Key)
		if !ok {
			continue
		}
		if own, has := obj.Props()[name]; has {
			// A nested literal is padded by the nested pattern.
			nested, _ := patternOf(prop.Target).(*parser.ObjectParameterPattern)
			value, _ := propertyValue(lit, name).(*parser.ObjectLiteral)
			if nested == nil || value == nil {
				continue
			}
			inner := c.padObjectDefault(own, value, nested)
			if inner == own {
				continue
			}
			if padded == obj {
				padded = cloneObjectTypeWithTypes(obj, func(t types.Type) types.Type { return t })
			}
			padded.SetProperty(name, inner)
			continue
		}
		if prop.Default == nil {
			continue
		}
		if padded == obj {
			padded = cloneObjectTypeWithTypes(obj, func(t types.Type) types.Type { return t })
		}
		padded.SetProperty(name, c.elementDefaultType(prop.Target, prop.Default))
		padded.OptionalProperties[name] = true
	}
	return padded
}

// elementDefaultType is the type a binding element takes from its default.
func (c *Checker) elementDefaultType(target, value parser.Expression) types.Type {
	p := &parser.Parameter{DefaultValue: value, SourcePattern: patternOf(target)}
	if t := c.literalDefaultType(p); t != nil {
		return t
	}
	c.visitParameterDefault(p, nil)
	if t := c.defaultType(p); t != nil {
		return t
	}
	return types.Any
}

// propertyValue is the value an object literal gives the property name.
func propertyValue(lit *parser.ObjectLiteral, name string) parser.Expression {
	for _, prop := range lit.Properties {
		if prop == nil {
			continue
		}
		if key, ok := literalPatternKey(prop.Key); ok && key == name {
			return prop.Value
		}
	}
	return nil
}

// tupleDefault is the type an array literal default has under an array
// pattern: a tuple, with the elements the pattern has a default for and the
// literal lacks. nil when it is not one.
func (c *Checker) tupleDefault(lit *parser.ArrayLiteral, pattern *parser.ArrayParameterPattern) types.Type {
	elements := pattern.Elements
	if n := len(elements); n == 0 || n == 1 && elements[0] != nil && elements[0].IsRest || hasTopLevelSpread(lit) {
		return nil
	}
	tuple := &types.TupleType{}
	for _, e := range lit.Elements {
		t := e.GetComputedType()
		if t == nil {
			t = types.Any
		}
		tuple.ElementTypes = append(tuple.ElementTypes, c.widenedDefault(e, t))
	}
	tuple.OptionalElements = make([]bool, len(tuple.ElementTypes))
	for i := len(lit.Elements); i < len(elements); i++ {
		e := elements[i]
		if e != nil && e.IsRest {
			break
		}
		t := types.Type(types.Any)
		if e != nil && e.Default != nil {
			t = c.elementDefaultType(e.Target, e.Default)
		}
		tuple.ElementTypes = append(tuple.ElementTypes, t)
		tuple.OptionalElements = append(tuple.OptionalElements, true)
	}
	return tuple
}

// checkParameterDefaults checks the default of each parameter in the function's
// scope, which is current. One that fits the written or contextual type of its
// parameter must be assignable to it (TS2322 on the parameter's name, as for a
// variable declaration).
func (c *Checker) checkParameterDefaults(ctx *FunctionCheckContext, paramTypes []types.Type) {
	if !slices.ContainsFunc(ctx.Parameters, func(p *parser.Parameter) bool { return p != nil && p.DefaultValue != nil }) {
		return
	}
	// paramTypes may leave out an explicit `this`.
	skipped := len(ctx.Parameters) - len(paramTypes)
	outer, inner := c.env, (*Environment)(nil)
	if !c.immediateBodies[ctx.Body] {
		// They run when the function is called.
		c.deferredContextDepth++
		defer func() { c.deferredContextDepth-- }()
	}
	if c.target() < 2015 || c.paramsRequireScopeChange(ctx.Parameters) {
		// The names the body declares are in the scope of the defaults too
		// (see checkParamInitializers).
		for _, st := range blockStatements(ctx.Body) {
			for _, name := range parser.DeclaredNames(st) {
				if _, param := outer.symbols[name]; !param {
					if inner == nil {
						inner = NewEnclosedEnvironment(outer)
					}
					inner.Define(name, types.Any, false)
				}
			}
		}
	}
	if this := ctx.Parameters[0]; this != nil && this.IsThis && this.TypeAnnotation != nil && this.ComputedType != nil {
		defer func(outer types.Type) { c.currentThisType = outer }(c.currentThisType)
		c.currentThisType = this.ComputedType
	}
	for i, param := range ctx.Parameters {
		if param == nil || i < skipped || paramTypes[i-skipped] == nil {
			continue
		}
		if param.DefaultValue != nil && !c.checkedParameterDefaults[param] {
			var expected types.Type
			if param.TypeAnnotation != nil {
				expected = paramTypes[i-skipped]
			} else if contextual := ctx.contextualType(i); contextual != nil {
				expected = paramTypes[i-skipped]
				if contextual == types.Unknown {
					expected = contextual
				}
			}
			if inner != nil {
				c.env = inner
			}
			c.checkParameterDefault(param, expected)
			c.env = outer
		}
		if param.SourcePattern != nil && i+1 < len(ctx.Parameters) {
			// The defaults after it may use the names it binds.
			if inner == nil {
				inner = NewEnclosedEnvironment(outer)
			}
			c.env = inner
			c.speculate(func() { c.bindPatternParameter(param) })
			c.env = outer
		}
	}
}

func (c *Checker) checkParameterDefault(param *parser.Parameter, expected types.Type) {
	if c.speculating == 0 {
		if c.checkedParameterDefaults == nil {
			c.checkedParameterDefaults = make(map[*parser.Parameter]bool)
		}
		c.checkedParameterDefaults[param] = true
	}
	c.visitParameterDefault(param, expected)
	given := param.DefaultValue.GetComputedType()
	if param.TypeAnnotation == nil && mentionsOneOf(expected, c.inferringParams) {
		return
	}
	if expected == nil || given == nil || c.assignableToFresh(param.DefaultValue, given, expected) {
		return
	}
	var errNode parser.Node = param.DefaultValue
	if param.Name != nil {
		errNode = param.Name
	}
	c.reportNotAssignable(errNode, param.DefaultValue, given, expected, headAssign)
}

// lateDefaults completes a parameter list with types that wait for the names
// the defaults read.
type lateDefaults struct {
	c          *Checker
	paramTypes []types.Type // without an explicit `this`
	typeParams []*types.TypeParameter
	params     []*parser.Parameter
	env        *Environment
	class      *types.AccessContext
	instance   *types.ObjectType
	this       types.Type
	// settled, if set, is called when paramTypes has changed.
	settled       func()
	running, done bool
}

// typeDefaultsLater has those of paramTypes, the types of params in a function
// declared in env, that are left any for a default typed once the names it
// reads are known: when the function is used, or its body checked. The list
// is completed in place: the copies of a signature share it.
func (c *Checker) typeDefaultsLater(paramTypes []types.Type, typeParams []*types.TypeParameter, params []*parser.Parameter, env *Environment) *lateDefaults {
	late := &lateDefaults{
		c: c, paramTypes: paramTypes, typeParams: typeParams, params: params, env: env,
		class: c.currentClassContext, instance: c.currentClassInstanceType,
	}
	if c.lateDefaults == nil {
		c.lateDefaults = map[*types.Type]*lateDefaults{}
	}
	c.lateDefaults[&paramTypes[0]] = late
	if c.deferMethodBodies {
		c.lateDefaultOrder = append(c.lateDefaultOrder, late)
	}
	return late
}

func (d *lateDefaults) settle() {
	if d.running || d.done {
		return
	}
	d.running = true
	defer func() { d.running = false }()
	c := d.c
	saved := c.saveFunctionContext()
	class, instance, reads := c.currentClassContext, c.currentClassInstanceType, c.tdzReads
	c.currentClassContext, c.currentClassInstanceType, c.currentThisType, c.tdzReads = d.class, d.instance, d.this, nil
	defer func() {
		c.restoreFunctionContext(saved)
		c.currentClassContext, c.currentClassInstanceType, c.tdzReads = class, instance, reads
	}()
	c.env = NewEnclosedEnvironment(d.env)
	for _, tp := range d.typeParams {
		c.env.DefineTypeParameter(tp.Name, tp)
	}
	scope := c.newDefaultScope(c.env, d.params, false)
	changed := false
	i := 0
	for _, p := range d.params {
		if p != nil && p.IsThis && p.TypeAnnotation != nil {
			scope.this = c.resolveTypeAnnotation(p.TypeAnnotation)
		}
		if p == nil || p.IsThis {
			continue
		}
		if defaultedParameter(p) && d.paramTypes[i] == types.Any {
			d.paramTypes[i] = scope.typeOf(p)
			changed = changed || d.paramTypes[i] != types.Any
		}
		scope.define(p, d.paramTypes[i])
		i++
	}
	if changed && d.settled != nil {
		d.settled()
	}
	if !scope.waiting {
		d.done = true
		delete(c.lateDefaults, &d.paramTypes[0])
	}
}

// settleDefaults completes the signatures of t, the type of a function or
// class being used, that wait for their parameters' defaults.
func (c *Checker) settleDefaults(t types.Type) {
	if len(c.lateDefaults) == 0 || c.deferMethodBodies {
		return
	}
	if g, ok := t.(*types.GenericType); ok {
		t = g.Body
	}
	obj, ok := t.(*types.ObjectType)
	if !ok {
		return
	}
	for _, sigs := range [][]*types.Signature{obj.CallSigs(), obj.ConstructSigs()} {
		for _, sig := range sigs {
			if len(sig.ParameterTypes) == 0 {
				continue
			}
			if late := c.lateDefaults[&sig.ParameterTypes[0]]; late != nil {
				late.settle()
			}
		}
	}
}

// settleAllDefaults completes the parameter lists of the program's
// declarations, now that those are all collected.
func (c *Checker) settleAllDefaults() {
	order := c.lateDefaultOrder
	c.lateDefaultOrder = nil
	for _, late := range order {
		late.settle()
	}
}

// memberParameters are the parameters of a class member whose types wait for
// their defaults, and, for a constructor with parameter properties, all their
// types.
type memberParameters struct {
	late  *lateDefaults
	types []types.Type
}

func (c *Checker) noteMemberDefaults(fn *parser.FunctionLiteral) *memberParameters {
	m := c.memberDefaults[fn]
	if m == nil {
		if c.memberDefaults == nil {
			c.memberDefaults = map[*parser.FunctionLiteral]*memberParameters{}
		}
		m = &memberParameters{}
		c.memberDefaults[fn] = m
	}
	return m
}

// constructorOf is the implementation of a class's constructor, nil if it has
// none.
func constructorOf(body *parser.ClassBody) *parser.FunctionLiteral {
	for _, method := range body.Methods {
		if method.Kind == "constructor" {
			return method.Value
		}
	}
	return nil
}

// typeConstructorParameters types the parameters of a class's constructor
// ahead of its signature when a parameter property takes its type from a
// default.
func (c *Checker) typeConstructorParameters(body *parser.ClassBody) {
	fn := constructorOf(body)
	if fn == nil || !slices.ContainsFunc(fn.Parameters, func(p *parser.Parameter) bool { return isParameterProperty(p) && defaultedParameter(p) }) {
		return
	}
	delete(c.memberDefaults, fn)
	paramTypes := c.extractParameterTypes(fn)
	c.noteMemberDefaults(fn).types = paramTypes
}

func isParameterProperty(p *parser.Parameter) bool {
	return p.IsPublic || p.IsPrivate || p.IsProtected || p.IsReadonly
}

// constructorParameterTypes is extractParameterTypes for a constructor.
func (c *Checker) constructorParameterTypes(fn *parser.FunctionLiteral) []types.Type {
	if m := c.memberDefaults[fn]; m != nil && m.types != nil {
		return m.types
	}
	return c.extractParameterTypes(fn)
}

// parameterPropertyType is the type of the property a constructor parameter
// with a default declares.
func (c *Checker) parameterPropertyType(p *parser.Parameter) types.Type {
	for fn, m := range c.memberDefaults {
		if i := slices.Index(fn.Parameters, p); i >= 0 && i < len(m.types) {
			return m.types[i]
		}
	}
	return types.Any
}

// ownMemberDefaults gives the members of a class whose parameters wait for
// their defaults the type `this` has in them: owner, the instance or, for
// static members, the class.
func (c *Checker) ownMemberDefaults(owner *types.ObjectType, body *parser.ClassBody, static bool) {
	if len(c.lateDefaults) == 0 {
		return
	}
	for _, method := range body.Methods {
		if method.Value == nil || method.IsStatic != static {
			continue
		}
		late := c.memberLateDefaults(method.Value)
		if late == nil {
			continue
		}
		late.this = owner
		if static {
			continue
		}
		late.instance = owner
		late.settled = func() {
			if method.Kind == "constructor" {
				c.retypeParameterProperties(owner, body, late.paramTypes)
			}
			if generic := c.instCache.genericOf(owner); generic != nil {
				c.refillInstances(generic)
			}
		}
	}
}

// memberLateDefaults is the parameter list of a class member if it waits for
// its defaults.
func (c *Checker) memberLateDefaults(fn *parser.FunctionLiteral) *lateDefaults {
	if m := c.memberDefaults[fn]; m != nil && m.late != nil {
		return m.late
	}
	if len(fn.TypeParameters) == 0 {
		return nil
	}
	obj, ok := fn.GetComputedType().(*types.ObjectType)
	if !ok || len(obj.CallSigs()) != 1 || len(obj.CallSigs()[0].ParameterTypes) == 0 {
		return nil
	}
	return c.lateDefaults[&obj.CallSigs()[0].ParameterTypes[0]]
}

// retypeParameterProperties gives the properties a constructor's parameters
// declare the types those took from their defaults.
func (c *Checker) retypeParameterProperties(owner *types.ObjectType, body *parser.ClassBody, paramTypes []types.Type) {
	i := 0
	for _, p := range constructorOf(body).Parameters {
		if p.IsThis {
			continue
		}
		if isParameterProperty(p) && defaultedParameter(p) && p.Name != nil {
			owner.Props()[p.Name.Value] = paramTypes[i]
		}
		i++
	}
}

// settleMemberDefaults completes the signatures of a class's members before
// their bodies are checked.
func (c *Checker) settleMemberDefaults(body *parser.ClassBody, static bool) {
	if c.deferMethodBodies || len(c.memberDefaults) == 0 && len(c.lateDefaults) == 0 {
		return
	}
	for _, method := range body.Methods {
		if method.Value == nil || method.IsStatic != static {
			continue
		}
		if late := c.memberLateDefaults(method.Value); late != nil {
			late.settle()
		}
	}
}
