package checker

import (
	"fmt"
	"slices"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// A function without a return type annotation may be used above its body, or
// by a class method checked before it. tsc infers the return type when it is
// first asked for; here a use of such a function has its body checked then,
// for the type alone: the body's errors are reported when it is reached.

// lateReturn is a function whose return type is not inferred yet.
type lateReturn struct {
	name parser.Node
	env  *Environment
	// infer checks the body and gives the signature its return type. It
	// returns the function's type if that is a new one.
	infer             func() types.Type
	running, circular bool
	// returning tells that the value of one of its own return statements is
	// being checked, and asked that the return type of another function was
	// needed there.
	returning, asked bool
}

// maxLateReturns bounds the functions waiting for each other's return type.
const maxLateReturns = 200

// inferLater has the return type of a function declaration, typed t in the
// current scope, inferred when it is used before its body is checked.
func (c *Checker) inferLater(fn *parser.FunctionLiteral, t *types.ObjectType, env *Environment) {
	if fn.ReturnTypeAnnotation != nil || fn.Body == nil || len(t.CallSigs()) != 1 {
		return
	}
	sig := t.CallSigs()[0]
	if sig.ReturnType != nil {
		return
	}
	c.addLateReturn(sig, functionErrorNode(fn), env, func() types.Type {
		// Without its type the function is not bound anew: callers keep this
		// signature, whose parameters may be completed later.
		computed := fn.GetComputedType()
		fn.SetComputedType(nil)
		c.checkFunctionLiteral(fn)
		if checked, ok := fn.GetComputedType().(*types.ObjectType); ok && len(checked.CallSigs()) == 1 {
			sig.ReturnType = c.renameTypeParameters(checked.CallSigs()[0].ReturnType, fn.TypeParameters, sig)
		}
		fn.SetComputedType(computed)
		return nil
	})
}

// renameTypeParameters is t, inferred from a body checked with type parameters
// of its own, in terms of those of sig. The nodes declare the latter again.
func (c *Checker) renameTypeParameters(t types.Type, nodes []*parser.TypeParameter, sig *types.Signature) types.Type {
	if t == nil || len(nodes) != len(sig.TypeParameters) {
		return t
	}
	subst := map[string]types.Type{}
	for i, node := range nodes {
		tp := &types.TypeParameterType{Parameter: sig.TypeParameters[i]}
		node.SetComputedType(tp)
		subst[tp.Parameter.Name] = tp
	}
	if len(subst) == 0 {
		return t
	}
	return c.substituteTypes(t, subst)
}

func (c *Checker) addLateReturn(sig *types.Signature, name parser.Node, env *Environment, infer func() types.Type) {
	if c.lateReturns == nil {
		c.lateReturns = map[*types.Signature]*lateReturn{}
	}
	class, instance := c.currentClassContext, c.currentClassInstanceType
	c.lateReturns[sig] = &lateReturn{name: name, env: env, infer: func() types.Type {
		saved := c.saveFunctionContext()
		savedClass, savedInstance, savedDeferred := c.currentClassContext, c.currentClassInstanceType, c.deferredContextDepth
		// The reads of the body are noted when it is reached.
		reads := c.tdzReads
		c.tdzReads = nil
		c.env, c.currentClassContext, c.currentClassInstanceType, c.deferredContextDepth = env, class, instance, 0
		defer func() {
			c.restoreFunctionContext(saved)
			c.currentClassContext, c.currentClassInstanceType, c.deferredContextDepth = savedClass, savedInstance, savedDeferred
			c.tdzReads = reads
		}()
		var t types.Type
		c.speculate(func() { t = infer() })
		return t
	}}
}

// inferMethodsLater is inferLater for the methods of a class that have no
// return type annotation. owner is the type they are members of, in which this
// is the type of `this`.
func (c *Checker) inferMethodsLater(owner *types.ObjectType, className string, body *parser.ClassBody, static bool) {
	if owner == nil {
		return
	}
	kind := types.AccessContextInstanceMethod
	if static {
		kind = types.AccessContextStaticMethod
	}
	for _, method := range body.Methods {
		if method.IsStatic != static || method.Kind != "method" || method.Value == nil || method.Value.Body == nil || method.Value.ReturnTypeAnnotation != nil {
			continue
		}
		name, known := getMethodKeyString(method.Key)
		if !known {
			continue
		}
		member, ok := owner.Props()[name].(*types.ObjectType)
		if !ok || len(member.CallSigs()) != 1 || member.CallSigs()[0].ReturnType != types.Any {
			continue
		}
		var generic *types.GenericType
		if !static {
			generic = c.instCache.genericOf(owner)
		}
		c.addLateReturn(member.CallSigs()[0], method.Key, c.env, func() types.Type {
			c.currentThisType = owner
			if !static {
				c.currentClassInstanceType = owner
			}
			c.setClassContext(className, kind)
			c.checkMethodBodyWithContext(method.Value)
			if c.refineMethodReturnType(owner, generic, body, method) {
				c.refillInstances(generic)
			}
			return owner.Props()[name]
		})
	}
}

// awaitsReturn reports whether t is the type of a function whose return type
// cannot be inferred yet, since the declarations its body may use are still
// being collected. `typeof f` waits until it can.
func (c *Checker) awaitsReturn(t types.Type) bool {
	return c.deferMethodBodies && c.lateReturnOf(t) != nil
}

// lateReturnOf is the function of type t if its return type is not inferred
// yet, and nil otherwise.
func (c *Checker) lateReturnOf(t types.Type) *lateReturn {
	fn, ok := t.(*types.ObjectType)
	if !ok || len(c.lateReturns) == 0 || len(fn.CallSigs()) != 1 {
		return nil
	}
	late := c.lateReturns[fn.CallSigs()[0]]
	if late == nil {
		return nil
	}
	if name, ok := late.name.(*parser.Identifier); ok && len(late.env.GetPendingOverloads(name.Value)) > 0 {
		return nil // callers see the overloads
	}
	return late
}

// settleReturn is t, the type of a function being used, with the return type
// its body gives. called tells that it is about to be called.
func (c *Checker) settleReturn(t types.Type, called bool) types.Type {
	if c.deferMethodBodies {
		return t
	}
	late := c.lateReturnOf(t)
	if late == nil {
		return t
	}
	if n := len(c.runningReturns); n > 0 {
		asking := c.runningReturns[n-1]
		asking.asked = called && asking.returning && c.functionNestingDepth == 1
	}
	if late.running {
		c.noteCircularReturn(late)
		return t
	}
	if len(c.runningReturns) > maxLateReturns {
		return t
	}
	late.running = true
	c.runningReturns = append(c.runningReturns, late)
	settled := late.infer()
	c.runningReturns = c.runningReturns[:len(c.runningReturns)-1]
	sig := t.(*types.ObjectType).CallSigs()[0]
	delete(c.lateReturns, sig)
	if c.inferredEarly == nil {
		c.inferredEarly = map[*types.Signature]bool{}
	}
	c.inferredEarly[sig] = true
	if late.circular {
		if c.noImplicitAny && !c.jsSource {
			c.reportOnce(func() {
				c.addErrorWithCode(late.name, errors.TS7023, fmt.Sprintf("'%s' implicitly has return type 'any' because it does not have a return type annotation and is referenced directly or indirectly in one of its return expressions.", propertyKeyText(nameExpression(late.name))))
			})
		}
	}
	if settled != nil {
		return settled
	}
	return t
}

// beginReturn notes that the value of a return statement is about to be
// checked. The function returned ends that.
func (c *Checker) beginReturn() func() {
	if len(c.runningReturns) == 0 || c.functionNestingDepth != 1 {
		return func() {}
	}
	late := c.runningReturns[len(c.runningReturns)-1]
	late.returning = true
	return func() { late.returning = false }
}

func nameExpression(n parser.Node) parser.Expression {
	e, _ := n.(parser.Expression)
	return e
}

// reportOnce runs report outside of any try, whose errors are dropped.
func (c *Checker) reportOnce(report func()) {
	errs, speculating := c.errors, c.speculating
	c.errors, c.speculating = nil, 0
	report()
	own := c.errors
	c.errors, c.speculating = errs, speculating
	if speculating > 0 {
		c.settledErrors = append(c.settledErrors, own...)
	} else {
		c.errors = append(c.errors, own...)
	}
}

// noteCircularReturn marks the functions whose return types wait for late's,
// which is itself being inferred, if what each returns is what asks.
func (c *Checker) noteCircularReturn(late *lateReturn) {
	i := slices.Index(c.runningReturns, late)
	if i < 0 {
		return
	}
	for _, l := range c.runningReturns[i:] {
		if !l.asked {
			return
		}
	}
	for _, l := range c.runningReturns[i:] {
		l.circular = true
	}
}

// returnedThis is what a method of owner returns where that is made of `this`,
// which in a subclass is an instance of that: nil when it cannot be told. The
// body has been checked.
func (c *Checker) returnedThis(owner *types.ObjectType, body parser.Node, async bool, inferred types.Type) types.Type {
	escapes := c.thisEscapes(owner, body)
	var parts []types.Type
	known := true
	returns := func(value parser.Expression) {
		var t types.Type = types.Undefined
		if value != nil {
			t = c.typeWithThis(owner, value, escapes)
		}
		if t == nil {
			known = false
			return
		}
		if async && !types.IsPolymorphicThis(t) {
			t = c.getAwaitedType(t)
		}
		parts = append(parts, c.rel.DeeplyWidenType(t))
	}
	if value, ok := body.(parser.Expression); ok {
		returns(value)
	} else {
		forEachEagerNode(body, func(n parser.Node) bool {
			if ret, ok := n.(*parser.ReturnStatement); ok {
				returns(ret.ReturnValue)
				return false
			}
			return known
		})
	}
	if !known || len(parts) == 0 {
		return nil
	}
	if admitsUndefined(inferred) {
		parts = append(parts, types.Undefined)
	}
	t := types.NewUnionType(parts...)
	if async {
		return c.createPromiseType(t)
	}
	return t
}

// thisInitializedType is the type of a property without a type annotation
// whose initializer reads `this`, now that it was checked against the instance
// type: nil to leave it as it is.
func (c *Checker) thisInitializedType(owner *types.ObjectType, prop *parser.PropertyDefinition) types.Type {
	t := c.initializedPropertyType(prop)
	if t == types.Any {
		return nil
	}
	if !c.mentionsClass(t, owner, 0) {
		arrow, isArrow := prop.Value.(*parser.ArrowFunctionLiteral)
		fn, ok := t.(*types.ObjectType)
		if !isArrow || !ok || len(fn.CallSigs()) != 1 || arrow.ReturnTypeAnnotation != nil {
			return t
		}
		sig := *fn.CallSigs()[0]
		if sig.ReturnType == nil || !c.mentionsClass(sig.ReturnType, owner, 0) {
			return t
		}
		if sig.ReturnType = c.returnedThis(owner, arrow.Body, arrow.IsAsync, sig.ReturnType); sig.ReturnType == nil {
			return nil
		}
		return types.NewFunctionType(&sig)
	}
	return c.typeWithThis(owner, prop.Value, true)
}

// typeWithThis is the type of e, an expression in a method of owner, with
// `this` for the types that come from it. escapes tells that local variables
// may hold `this`.
func (c *Checker) typeWithThis(owner *types.ObjectType, e parser.Expression, escapes bool) types.Type {
	computed := e.GetComputedType()
	if computed == nil {
		return nil
	}
	if !c.mentionsClass(computed, owner, 0) {
		return computed
	}
	switch e := e.(type) {
	case *parser.ThisExpression:
		return &types.TypeParameterType{Parameter: types.PolymorphicThis}
	case *parser.TernaryExpression:
		a, b := c.typeWithThis(owner, e.Consequence, escapes), c.typeWithThis(owner, e.Alternative, escapes)
		if a == nil || b == nil {
			return nil
		}
		return types.NewUnionType(a, b)
	case *parser.InfixExpression:
		a, b := c.typeWithThis(owner, e.Left, escapes), c.typeWithThis(owner, e.Right, escapes)
		if a == nil || b == nil {
			return nil
		}
		switch e.Operator {
		case "??":
			return types.NewUnionType(types.RemoveNullishTypes(a), b)
		case "||":
			return types.NewUnionType(types.RemoveFalsyTypes(a), b)
		}
	case *parser.ArrayLiteral:
		var elements []types.Type
		for _, el := range e.Elements {
			t := c.typeWithThis(owner, el, escapes)
			if _, spread := el.(*parser.SpreadElement); spread || t == nil {
				return nil
			}
			elements = append(elements, c.rel.DeeplyWidenType(t))
		}
		return &types.ArrayType{ElementType: types.NewUnionType(elements...)}
	case *parser.CallExpression:
		// A chain: this.a().b() is what b says of `this`.
		access, ok := e.Function.(*parser.MemberExpression)
		if !ok {
			break
		}
		name, ok := access.Property.(*parser.Identifier)
		if _, isSuper := access.Object.(*parser.SuperExpression); isSuper && ok {
			if ret := c.declaredReturn(c.baseMemberOf(owner, name.Value)); ret != nil {
				return ret
			}
			break
		}
		object := c.typeWithThis(owner, access.Object, escapes)
		if !ok || object == nil {
			break
		}
		if !types.IsPolymorphicThis(object) {
			// Whatever `this` is among the arguments, a function that is not
			// generic returns the same.
			fn, ok := access.GetComputedType().(*types.ObjectType)
			if ok && len(fn.CallSigs()) == 1 && len(fn.CallSigs()[0].TypeParameters) == 0 && !types.MentionsTypeParameter(object, types.PolymorphicThis) {
				return computed
			}
			break
		}
		if ret := c.declaredReturn(c.memberOf(owner, name.Value)); ret != nil {
			return ret
		}
	case *parser.MemberExpression:
		name, ok := e.Property.(*parser.Identifier)
		if !ok {
			break
		}
		if object := c.typeWithThis(owner, e.Object, escapes); object != nil && types.IsPolymorphicThis(object) {
			if member := c.memberOf(owner, name.Value); member != nil && member != types.Any && !owner.IsPropertyOptional(name.Value) {
				return member
			}
		}
	case *parser.NewExpression:
		if _, named := e.Constructor.(*parser.Identifier); named {
			made := genericOfInstance(computed)
			if made == nil || made == c.instCache.genericOf(owner) || !c.thisEscapes(owner, e) {
				return computed
			}
		}
	}
	if !escapes && !c.thisEscapes(owner, e) {
		return computed
	}
	// What a call made of `this` it was given: this.ready.then(() => this).
	return c.withPolymorphicThis(computed, owner, 0)
}

// genericOfInstance is the generic that t instantiates, or nil.
func genericOfInstance(t types.Type) *types.GenericType {
	switch t := t.(type) {
	case *types.InstantiatedType:
		return t.Generic
	case *types.ObjectType:
		return t.Instantiates
	}
	return nil
}

// withPolymorphicThis is t with `this` for each owner in it, or nil if t is
// made of parts that cannot be rebuilt.
func (c *Checker) withPolymorphicThis(t types.Type, owner *types.ObjectType, depth int) types.Type {
	if !c.mentionsClass(t, owner, depth) {
		return t
	}
	all := func(ts []types.Type) []types.Type {
		with := make([]types.Type, len(ts))
		for i, m := range ts {
			if with[i] = c.withPolymorphicThis(m, owner, depth+1); with[i] == nil {
				return nil
			}
		}
		return with
	}
	switch tt := t.(type) {
	case *types.TypeParameterType:
		return tt
	case *types.UnionType:
		if members := all(tt.Types); members != nil {
			return types.NewUnionType(members...)
		}
	case *types.ArrayType:
		if elem := c.withPolymorphicThis(tt.ElementType, owner, depth+1); elem != nil {
			return &types.ArrayType{ElementType: elem}
		}
	case *types.TupleType:
		if elements := all(tt.ElementTypes); elements != nil {
			cp := *tt
			cp.ElementTypes = elements
			return &cp
		}
	case *types.ReadonlyType:
		if inner := c.withPolymorphicThis(tt.InnerType, owner, depth); inner != nil {
			return types.NewReadonlyType(inner)
		}
	case *types.InstantiatedType:
		if args := all(tt.TypeArguments); args != nil {
			return types.NewInstantiatedType(tt.Generic, args)
		}
	case *types.ObjectType:
		if tt == owner {
			return &types.TypeParameterType{Parameter: types.PolymorphicThis}
		}
		if tt.Instantiates != nil && len(tt.GenericArgs) == len(tt.Instantiates.TypeParameters) {
			if args := all(tt.GenericArgs); args != nil {
				return c.instantiateGenericType(tt.Instantiates, args, nil)
			}
		} else if tt.IsClassInstance() {
			return tt // a base class, which a subclass has too
		}
	}
	return nil
}

// checkAssignedToThis reports `this.next = v` where next is declared with
// `this` and v is an instance of the class that need not be one of a subclass.
func (c *Checker) checkAssignedToThis(node *parser.AssignmentExpression) {
	target, ok := node.Left.(*parser.MemberExpression)
	if !ok || c.currentClassInstanceType == nil || c.currentThisType != types.Type(c.currentClassInstanceType) {
		return
	}
	name, ok := target.Property.(*parser.Identifier)
	if _, own := target.Object.(*parser.ThisExpression); !own || !ok {
		return
	}
	owner := c.currentClassInstanceType
	declared := c.memberOf(owner, name.Value)
	if declared == nil || !types.MentionsTypeParameter(declared, types.PolymorphicThis) {
		return
	}
	if owner.IsPropertyOptional(name.Value) {
		declared = types.NewUnionType(declared, types.Undefined)
	}
	if t := c.typeWithThis(owner, node.Value, true); t != nil && t != types.Any && !types.MentionsTypeParameter(t, types.PolymorphicThis) && !c.rel.IsAssignable(t, declared) {
		c.reportNotAssignable(node.Left, node.Value, t, declared, headAssign)
	}
}

// declaredReturn is what a method of type t is declared to return, or nil if
// that is not known without the arguments of a call.
func (c *Checker) declaredReturn(t types.Type) types.Type {
	sig := onlyCallSignature(t)
	if sig == nil || sig.ReturnType == nil || sig.ReturnType == types.Any {
		return nil
	}
	if len(sig.TypeParameters) > 0 && !types.IsPolymorphicThis(sig.ReturnType) {
		return nil
	}
	return sig.ReturnType
}

// baseMemberOf is the declared type of a member of the class owner extends.
func (c *Checker) baseMemberOf(owner *types.ObjectType, name string) types.Type {
	for _, base := range owner.Bases() {
		if obj, ok := base.(*types.ObjectType); ok {
			if t := c.memberOf(obj, name); t != nil {
				return t
			}
		}
	}
	return nil
}

// memberOf is the declared type of a member of owner or of a class it extends.
func (c *Checker) memberOf(owner *types.ObjectType, name string) types.Type {
	if t := owner.Props()[name]; t != nil {
		return t
	}
	return owner.GetEffectiveProperties()[name]
}

// thisEscapes reports whether node, in a method of owner, uses `this` other
// than to read a member whose type does not depend on it.
func (c *Checker) thisEscapes(owner *types.ObjectType, node parser.Node) bool {
	found := false
	forEachNode(node, func(n parser.Node) bool {
		if found {
			return false
		}
		switch n := n.(type) {
		case *parser.FunctionLiteral, *parser.ClassExpression:
			return false
		case *parser.MemberExpression:
			if _, ok := n.Object.(*parser.ThisExpression); ok {
				name, ok := n.Property.(*parser.Identifier)
				if !ok {
					found = true
					return false
				}
				member := c.memberOf(owner, name.Value)
				if fn, ok := member.(*types.ObjectType); ok && len(fn.CallSigs()) == 1 && c.lateReturns[fn.CallSigs()[0]] != nil {
					found = true
				}
				found = found || member == nil || member == types.Any || types.MentionsTypeParameter(member, types.PolymorphicThis)
				return false
			}
		case *parser.ThisExpression:
			found = true
		}
		return !found
	})
	return found
}

// mentionsClass reports whether a value of type t may hold an instance of
// owner or of a class it extends.
func (c *Checker) mentionsClass(t types.Type, owner *types.ObjectType, depth int) bool {
	if t == nil || depth > 4 {
		return false
	}
	some := func(ts []types.Type) bool {
		return slices.ContainsFunc(ts, func(m types.Type) bool { return c.mentionsClass(m, owner, depth+1) })
	}
	switch tt := t.(type) {
	case *types.TypeParameterType:
		return types.IsPolymorphicThis(tt)
	case *types.UnionType:
		return some(tt.Types)
	case *types.IntersectionType:
		return some(tt.Types)
	case *types.ArrayType:
		return c.mentionsClass(tt.ElementType, owner, depth+1)
	case *types.TupleType:
		return some(tt.ElementTypes)
	case *types.ReadonlyType:
		return c.mentionsClass(tt.InnerType, owner, depth)
	case *types.InstantiatedType:
		return some(tt.TypeArguments)
	case *types.ObjectType:
		if tt == owner {
			return true
		}
		if tt.IsClassInstance() {
			return some(tt.GenericArgs) || c.rel.IsAssignable(owner, tt)
		}
		if len(tt.GenericArgs) > 0 {
			return some(tt.GenericArgs)
		}
		if tt.ObjectLiteral {
			for _, p := range tt.Props() {
				if c.mentionsClass(p, owner, depth+1) {
					return true
				}
			}
		}
	}
	return false
}
