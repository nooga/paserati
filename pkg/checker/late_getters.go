package checker

import (
	"fmt"
	"slices"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// A getter may return something made of the very variable whose initializer
// it is written in:
//
//	const Node = z.object({ v: z.string(), get next() { return Node.optional(); } });
//
// tsc works out next's type when it is first asked for, by when Node has one.
// Here the body is checked once every variable it reads that is still being
// initialized has its type; until then the property holds a types.LateType.

// openInit is a variable without a type annotation whose initializer is being
// checked.
type openInit struct {
	name    *parser.Identifier
	value   parser.Expression
	env     *Environment
	fnDepth int // deferringFunctions where it is declared
	closed  bool
	// circular is set once the initializer was found to read the variable
	// itself (TS7022).
	circular bool
}

// lateGetter is a getter whose type waits for variables to be initialized.
type lateGetter struct {
	typ    *types.LateType
	getter *parser.MethodDefinition
	waits  []*openInit
	// roots are the types of variables initialized in the meantime: they may
	// hold typ.
	roots []types.Type
	check func() types.Type // checks the body and returns the type

	running, circular bool
	result            types.Type
}

// openInitializer notes that the initializer of name, declared in env without
// a type annotation, is about to be checked. closeInitializer ends it.
func (c *Checker) openInitializer(name *parser.Identifier, value parser.Expression, env *Environment) *openInit {
	if name == nil {
		return nil
	}
	o := &openInit{name: name, value: value, env: env, fnDepth: c.deferringFunctions()}
	c.openInits = append(c.openInits, o)
	return o
}

// bindAnnotatedArrow gives the variable an arrow function initializes the type
// its annotations state, for what its body says of it:
// `const depth = (t: Tree): number => … depth(t.left) …`.
func (c *Checker) bindAnnotatedArrow(node *parser.ArrowFunctionLiteral, declared func() types.Type) {
	if node.ReturnTypeAnnotation == nil || hasUntypedParams(node.Parameters, node.RestParameter) {
		return
	}
	for _, o := range c.openInits {
		if o.value != parser.Expression(node) {
			continue
		}
		if t, _, ok := o.env.Resolve(o.name.Value); ok && t == types.Any {
			o.env.Update(o.name.Value, declared())
		}
		return
	}
}

// hasUntypedParams reports whether a parameter has neither an annotation nor
// a default value.
func hasUntypedParams(params []*parser.Parameter, rest *parser.RestParameter) bool {
	for _, p := range params {
		if p == nil || p.TypeAnnotation == nil && p.DefaultValue == nil {
			return true
		}
	}
	return rest != nil && rest.TypeAnnotation == nil
}

// typed is the type of o's variable when its initializer has type t: any if
// that was worked out from the variable itself.
func (o *openInit) typed(t types.Type) types.Type {
	if o != nil && o.circular {
		return types.Any
	}
	return t
}

// closeInitializer gives the getters that waited for o their types. t is the
// type o's variable has from now on.
func (c *Checker) closeInitializer(o *openInit, t types.Type) {
	if o == nil {
		return
	}
	o.closed = true
	if i := slices.Index(c.openInits, o); i >= 0 {
		c.openInits = slices.Delete(c.openInits, i, i+1)
	}
	if len(c.lateGetters) == 0 {
		return
	}
	known := map[*types.LateType]types.Type{}
	var roots []types.Type
	var waiting []*lateGetter
	for _, l := range c.lateGetters {
		if slices.ContainsFunc(l.waits, func(w *openInit) bool { return !w.closed }) {
			l.roots = append(l.roots, t)
			waiting = append(waiting, l)
		}
	}
	due := c.lateGetters
	c.lateGetters = waiting
	for _, l := range due {
		if slices.Contains(waiting, l) {
			continue
		}
		known[l.typ] = c.lateGetterType(l)
		roots = append(roots, l.roots...)
	}
	if len(known) > 0 {
		types.ReplaceLate(append(roots, t), known)
		c.redoUnsettled()
	}
}

// unsettledWork is what was worked out while the type of some getter was not
// known, and may have been decided without it: zod's output type of an object
// asks of each property whether it may be undefined.
type unsettledWork struct {
	getters int // whose type is not known yet
	// recursive is set for good once there was one.
	recursive bool
	filled    []func()
	aliases   []genericInstKey
}

// noteFilled has the members of obj filled in again, source's with
// substitution applied, once all getters have their types.
func (c *Checker) noteFilled(source, obj *types.ObjectType, substitution map[string]types.Type, env *Environment) {
	if c.unsettled.getters == 0 {
		return
	}
	c.unsettled.filled = append(c.unsettled.filled, func() {
		saved := c.env
		c.env = env
		obj.ResetMembers()
		c.substituteMembersLazily(source, obj, substitution, map[types.Type]types.Type{source: obj})
		c.env = saved
	})
}

// memberFills are the objects being filled in, for one member of one to lead
// back to another member of it.
type memberFills struct {
	depth int
	// objs are those filled in since the outermost one began, and leaked the
	// members among them that were read before they were known.
	objs   []types.Type
	leaked map[*types.LateType]bool
}

// lateMembers gives obj, about to be filled in with source's members, those
// members as late types first, each worked out by sub. One of them may lead
// back to obj: zod's output of a nullable schema asks whether the schema
// inside has an output, and a recursive schema's inside is itself. A read of
// obj meanwhile finds the member, and works out that one.
// The function returned ends the filling in.
func (c *Checker) lateMembers(source, obj *types.ObjectType, sub func(types.Type) types.Type) func() {
	if !c.unsettled.recursive {
		return func() {}
	}
	fills := &c.memberFills
	fills.depth++
	fills.objs = append(fills.objs, obj)
	for _, name := range source.PropertyNames() {
		member := source.Props()[name]
		env, running := c.env, false
		late := &types.LateType{}
		late.Resolve = func() types.Type {
			if running {
				if fills.leaked == nil {
					fills.leaked = map[*types.LateType]bool{}
				}
				fills.leaked[late] = true
				return nil
			}
			running = true
			saved := c.env
			c.env = env
			defer func() { c.env, running = saved, false }()
			return sub(member)
		}
		obj.SetProperty(name, late)
	}
	return func() {
		fills.depth--
		if fills.depth > 0 {
			return
		}
		objs, leaked := fills.objs, fills.leaked
		fills.objs, fills.leaked = nil, nil
		if len(leaked) == 0 {
			return
		}
		known := make(map[*types.LateType]types.Type, len(leaked))
		for late := range leaked {
			if t := types.Unwrap(late); t != types.Type(late) {
				known[late] = t
			}
		}
		types.ReplaceLate(objs, known)
	}
}

func (c *Checker) redoUnsettled() {
	if c.unsettled.getters > 0 {
		return
	}
	filled, aliases := c.unsettled.filled, c.unsettled.aliases
	c.unsettled = unsettledWork{recursive: true}
	clear(c.thisViews)
	for _, key := range aliases {
		delete(c.instCache.inst, key)
	}
	for _, refill := range filled {
		refill()
	}
}

// lateGetterType is l's type, or nil while it cannot be told.
func (c *Checker) lateGetterType(l *lateGetter) types.Type {
	if l.result != nil {
		return l.result
	}
	if l.running || slices.ContainsFunc(l.waits, func(w *openInit) bool { return !w.closed }) {
		return nil
	}
	l.running = true
	c.runningGetters = append(c.runningGetters, l)
	t := l.check()
	c.runningGetters = c.runningGetters[:len(c.runningGetters)-1]
	l.running = false
	if t == nil || l.circular {
		t = types.Any
	}
	l.result = t
	c.unsettled.getters--
	return t
}

// readMember is the type t of a member as an expression reads it. A getter
// whose own body reads it, directly or through other getters, is any (TS7023).
func (c *Checker) readMember(t types.Type) types.Type {
	late, ok := t.(*types.LateType)
	if !ok {
		return t
	}
	if r := types.Unwrap(t); r != t {
		return r
	}
	if i := slices.IndexFunc(c.runningGetters, func(l *lateGetter) bool { return l.typ == late }); i >= 0 {
		for _, l := range c.runningGetters[i:] {
			l.circular = true
		}
	}
	return types.Any
}

// readJoined reads the members of ts that tsc reads to join several types into
// one, looking for a member that tells them apart: those up to the first of a
// literal type. A getter that joins the object it is a member of with
// something else (`cond ? node : null`) needs its own type for that.
func (c *Checker) readJoined(ts ...types.Type) {
	if len(c.runningGetters) == 0 || len(ts) < 2 || !slices.ContainsFunc(ts[1:], func(t types.Type) bool { return t != ts[0] }) {
		return
	}
	for _, t := range ts {
		obj, ok := t.(*types.ObjectType)
		if !ok {
			continue
		}
		for _, name := range obj.PropertyNames() {
			if isUnitType(c.readMember(obj.Props()[name])) {
				break
			}
		}
	}
}

// readBySpread has the getters of an object literal with a spread, whose type
// is made from the types of its members, read at once: one that returns a
// variable being initialized makes that circular (TS7022, TS7023).
func (c *Checker) readBySpread(fields map[string]types.Type) {
	for name, t := range fields {
		late, ok := t.(*types.LateType)
		if !ok {
			continue
		}
		i := slices.IndexFunc(c.lateGetters, func(l *lateGetter) bool { return l.typ == late })
		if i < 0 {
			continue
		}
		l := c.lateGetters[i]
		read := c.openInitsReturned(l.getter.Value)
		if len(read) == 0 {
			continue
		}
		for _, o := range read {
			c.reportCircularInitializer(o)
		}
		l.circular = true
		fields[name] = types.Any
	}
}

// openInitsReturned are the variables still being initialized that getter,
// without a return type annotation, reads in what it returns.
func (c *Checker) openInitsReturned(getter *parser.FunctionLiteral) []*openInit {
	if getter.ReturnTypeAnnotation != nil {
		return nil
	}
	var found []*openInit
	forEachEagerNode(getter.Body, func(n parser.Node) bool {
		if ret, ok := n.(*parser.ReturnStatement); ok && ret.ReturnValue != nil {
			forEachEagerNode(ret.ReturnValue, func(n parser.Node) bool {
				if id, ok := n.(*parser.Identifier); ok {
					found = append(found, c.openInitsRead(id)...)
				}
				return true
			})
			return false
		}
		return true
	})
	return found
}

// lateGetter makes the type of getter, a property of an object literal, wait
// if its body reads a variable that is still being initialized. nil if it does
// not. this is the type of `this` in the literal.
func (c *Checker) lateGetter(getter *parser.MethodDefinition, this types.Type) types.Type {
	if len(c.openInits) == 0 || getter.Value == nil {
		return nil
	}
	var waits []*openInit
	if annotation := getter.Value.ReturnTypeAnnotation; annotation != nil {
		waits = c.openInitsRead(annotation)
	} else {
		waits = c.openInitsRead(getter.Value.Body)
	}
	if len(waits) == 0 {
		return nil
	}
	speculative := c.speculating > 0
	at := c.saveFunctionContext()
	c.restoreFunctionContext(at)
	class, instance := c.currentClassContext, c.currentClassInstanceType
	l := &lateGetter{getter: getter, waits: waits}
	l.check = func() (t types.Type) {
		saved := c.saveFunctionContext()
		savedClass, savedInstance, savedMethod := c.currentClassContext, c.currentClassInstanceType, c.inObjectMethod
		c.restoreFunctionContext(at)
		c.currentClassContext, c.currentClassInstanceType, c.inObjectMethod = class, instance, true
		c.currentThisType = this
		defer func() {
			c.restoreFunctionContext(saved)
			c.currentClassContext, c.currentClassInstanceType, c.inObjectMethod = savedClass, savedInstance, savedMethod
		}()
		run := func() {
			c.visit(getter)
			t = c.getterType(getter)
			if l.circular && c.noImplicitAny {
				c.addErrorWithCode(getter.Key, errors.TS7023, fmt.Sprintf("'%s' implicitly has return type 'any' because it does not have a return type annotation and is referenced directly or indirectly in one of its return expressions.", propertyKeyText(getter.Key)))
			}
		}
		if speculative {
			c.speculate(run)
		} else {
			run()
		}
		return t
	}
	l.typ = &types.LateType{Resolve: func() types.Type { return c.lateGetterType(l) }}
	c.lateGetters = append(c.lateGetters, l)
	c.unsettled.getters++
	c.unsettled.recursive = true
	return l.typ
}

// getterType is the type of the property getter, once visited, declares.
func (c *Checker) getterType(getter *parser.MethodDefinition) types.Type {
	if obj, ok := getter.GetComputedType().(*types.ObjectType); ok && obj.IsCallable() && len(obj.CallSigs()) > 0 {
		return obj.CallSigs()[0].ReturnType
	}
	return types.Any
}

// openInitsRead are the variables still being initialized that node names,
// in nested functions and `typeof` queries too.
func (c *Checker) openInitsRead(node parser.Node) []*openInit {
	var found []*openInit
	forEachNode(node, func(n parser.Node) bool {
		var name string
		switch n := n.(type) {
		case *parser.Identifier:
			name = n.Value
		case *parser.TypeofTypeExpression:
			name = n.Identifier
		default:
			return true
		}
		for _, o := range c.openInits {
			if o.name.Value == name && !slices.Contains(found, o) && c.definingEnv(name) == o.env {
				found = append(found, o)
			}
		}
		return true
	})
	return found
}

func propertyKeyText(key parser.Expression) string {
	switch k := key.(type) {
	case *parser.Identifier:
		return k.Value
	case *parser.StringLiteral:
		return k.Value
	}
	return key.String()
}

// noteCircularInitializer reports TS7022 for a variable without a type
// annotation that its own initializer reads, other than in a function that
// runs later: its type would come from itself. It reports whether name is one.
func (c *Checker) noteCircularInitializer(name string) bool {
	if len(c.openInits) == 0 || c.deferredContextDepth > 0 {
		return false
	}
	for _, o := range c.openInits {
		if o.name.Value != name || c.deferringFunctions() > o.fnDepth || c.definingEnv(name) != o.env {
			continue
		}
		c.reportCircularInitializer(o)
		return true
	}
	return false
}

func (c *Checker) reportCircularInitializer(o *openInit) {
	if !o.circular && c.noImplicitAny {
		c.addErrorWithCode(o.name, errors.TS7022, fmt.Sprintf("'%s' implicitly has type 'any' because it does not have a type annotation and is referenced directly or indirectly in its own initializer.", o.name.Value))
	}
	o.circular = true
}
