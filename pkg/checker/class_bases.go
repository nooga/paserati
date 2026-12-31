package checker

import (
	"fmt"
	"slices"
	"strings"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// What a class owes its base, however the base is written (`Base`,
// `ns.Base`, `Base<string>`, `mixin(Base)`) and wherever it is declared: the
// arguments of super() and the abstract members.

// checkSuperArguments checks the arguments of node, a super() call in the
// constructor of the class instance is an instance of, like those of any
// other call.
func (c *Checker) checkSuperArguments(node *parser.CallExpression, super *parser.SuperExpression, instance *types.ObjectType) {
	sigs := c.superConstructSignatures(instance)
	if len(sigs) == 0 {
		// FIXME: a superclass whose constructor type is not modelled (the
		// global Object) leaves the super call unchecked.
		for _, arg := range node.Arguments {
			c.visit(arg)
		}
		return
	}
	callee := types.NewObjectType()
	callee.Materialize()
	callee.CallSignatures = sigs
	if len(node.TypeArguments) > 0 {
		c.addErrorWithCode(node.TypeArguments[0], "TS2754", "'super' may not use type arguments.")
	}
	standIn := &parser.Identifier{Token: super.Token, Value: "super"}
	call := &parser.CallExpression{Token: node.Token, Function: standIn, Arguments: node.Arguments}
	savedCallee, savedType := c.presetCallee, c.presetCalleeType
	c.presetCallee, c.presetCalleeType = standIn, callee
	c.checkCallExpression(call)
	c.presetCallee, c.presetCalleeType = savedCallee, savedType
}

func (c *Checker) superConstructSignatures(instance *types.ObjectType) []*types.Signature {
	meta := instance.ClassMeta
	ctor := meta.SuperConstructorType
	name, _, _ := strings.Cut(meta.SuperClassName, "<")
	if named, _, found := c.env.Resolve(name); found {
		if g, ok := named.(*types.GenericType); ok {
			c.checkBaseTypeArguments(instance, g)
		} else if _, known := ctor.(*types.ObjectType); !known {
			ctor = named // known by now
		}
	}
	if obj, ok := ctor.(*types.ObjectType); ok {
		return obj.ConstructSigs()
	}
	return nil
}

// builtinBaseConstructor is the constructor a class extends that names a
// built-in collection or Promise with its type arguments (`extends
// Map<string, number>`). Those are declared as functions that return the
// generic instance type, so what they construct is made here; nil for any
// other constructor.
func (c *Checker) builtinBaseConstructor(ctor types.Type, args []types.Type) types.Type {
	if constructsArray(ctor) {
		if len(args) != 1 {
			return types.Any
		}
		return c.arrayBaseConstructor(ctor.(*types.ObjectType), args[0])
	}
	instance := c.builtinGenericCtorResult(ctor, args, nil)
	if instance == nil {
		return nil
	}
	obj, ok := instance.(*types.ObjectType)
	if !ok {
		return types.Any
	}
	name := obj.GenericName
	base := types.NewObjectType()
	base.Materialize()
	if from, isObject := ctor.(*types.ObjectType); isObject {
		for _, member := range from.PropertyNames() {
			base.SetProperty(member, from.Props()[member])
		}
	}
	iterable := func(of types.Type) types.Type {
		if g, isGeneric := c.globalType("Iterable").(*types.GenericType); isGeneric {
			return types.NewUnionType(types.NewInstantiatedType(g, []types.Type{of}), types.Null)
		}
		return types.Any
	}
	sig := &types.Signature{ReturnType: obj, IsVariadic: true, RestParameterType: &types.ArrayType{ElementType: types.Any}}
	switch {
	case (name == "Map" || name == "WeakMap") && len(args) == 2:
		sig = types.SigOptional([]types.Type{iterable(&types.ReadonlyType{InnerType: &types.TupleType{ElementTypes: args}})}, obj, []bool{true})
	case (name == "Set" || name == "WeakSet") && len(args) == 1:
		sig = types.SigOptional([]types.Type{iterable(args[0])}, obj, []bool{true})
	case name == "Promise" && len(args) == 1:
		resolve := types.NewSimpleFunction([]types.Type{types.NewUnionType(args[0], c.promiseLikeOf(args[0]))}, types.Void)
		reject := types.NewOptionalFunction([]types.Type{types.Any}, types.Void, []bool{true})
		sig = &types.Signature{ParameterTypes: []types.Type{types.NewSimpleFunction([]types.Type{resolve, reject}, types.Void)}, ReturnType: obj}
	}
	base.ConstructSignatures = []*types.Signature{sig}
	return base
}

// arrayBaseConstructor is the constructor of `extends Array<elem>`.
func (c *Checker) arrayBaseConstructor(from *types.ObjectType, elem types.Type) types.Type {
	instance := c.arrayMembersObject(elem, false)
	base := types.NewObjectType()
	base.Materialize()
	for _, member := range from.PropertyNames() {
		base.SetProperty(member, from.Props()[member])
	}
	base.ConstructSignatures = []*types.Signature{
		{ParameterTypes: []types.Type{types.Number}, ParameterNames: []string{"arrayLength"}, OptionalParams: []bool{true}, ReturnType: instance},
		{ParameterNames: []string{"items"}, IsVariadic: true, RestParameterType: &types.ArrayType{ElementType: elem}, ReturnType: instance},
	}
	return base
}

func constructsArray(ctor types.Type) bool {
	obj, ok := ctor.(*types.ObjectType)
	if !ok || len(obj.ConstructSigs()) == 0 {
		return false
	}
	_, array := obj.ConstructSigs()[0].ReturnType.(*types.ArrayType)
	return array
}

// globalType is the global type of that name, whatever shadows it here.
func (c *Checker) globalType(name string) types.Type {
	t, _ := c.globalEnvironment().ResolveType(name)
	return t
}

func (c *Checker) promiseLikeOf(t types.Type) types.Type {
	if g, ok := c.globalType("PromiseLike").(*types.GenericType); ok {
		return types.NewInstantiatedType(g, []types.Type{t})
	}
	return types.Any
}

// checkAbstractMembersImplemented reports the members a concrete class
// inherits only as abstract ones.
func (c *Checker) checkAbstractMembersImplemented(node *parser.ClassDeclaration, instance *types.ObjectType) {
	if node.IsAbstract || len(instance.Bases()) == 0 {
		return
	}
	var missing []string
	var collect func(t types.Type, depth int)
	collect = func(t types.Type, depth int) {
		obj, ok := t.(*types.ObjectType)
		if !ok || depth > 100 {
			return
		}
		if obj.ClassMeta != nil {
			var own []string
			for name, info := range obj.ClassMeta.MemberAccess {
				if info.IsAbstract && !slices.Contains(missing, name) {
					if found, abstract := inheritedMember(instance, name, 0); found && abstract {
						own = append(own, name)
					}
				}
			}
			slices.Sort(own)
			missing = append(missing, own...)
		}
		for _, base := range obj.Bases() {
			collect(base, depth+1)
		}
	}
	for _, base := range instance.Bases() {
		collect(base, 0)
	}
	if len(missing) == 0 {
		return
	}
	base := instance.Bases()[0].String()
	quoted := make([]string, len(missing))
	for i, name := range missing {
		quoted[i] = "'" + name + "'"
	}
	list, more := strings.Join(quoted, ", "), ""
	if len(missing) > 5 {
		list, more = strings.Join(quoted[:4], ", "), fmt.Sprintf(" and %d more", len(missing)-4)
	}
	if node.Expression != nil {
		switch {
		case len(missing) == 1:
			c.addErrorWithCode(node.Expression, "TS2653", fmt.Sprintf("Non-abstract class expression does not implement inherited abstract member %s from class '%s'.", quoted[0], base))
		case more != "":
			c.addErrorWithCode(node.Expression, "TS2650", fmt.Sprintf("Non-abstract class expression is missing implementations for the following members of '%s': %s%s.", base, list, more))
		default:
			c.addErrorWithCode(node.Expression, "TS2656", fmt.Sprintf("Non-abstract class expression is missing implementations for the following members of '%s': %s.", base, list))
		}
		return
	}
	switch {
	case len(missing) == 1:
		c.addErrorWithCode(node.Name, errors.TS2515, fmt.Sprintf("Non-abstract class '%s' does not implement inherited abstract member %s from class '%s'.", node.Name.Value, missing[0], base))
	case more != "":
		c.addErrorWithCode(node.Name, errors.TS2655, fmt.Sprintf("Non-abstract class '%s' is missing implementations for the following members of '%s': %s%s.", node.Name.Value, base, list, more))
	default:
		c.addErrorWithCode(node.Name, errors.TS2654, fmt.Sprintf("Non-abstract class '%s' is missing implementations for the following members of '%s': %s.", node.Name.Value, base, list))
	}
}

// inheritedMember reports whether t has the instance member name, and
// whether no class it comes from implements it.
func inheritedMember(t types.Type, name string, depth int) (found, abstract bool) {
	obj, ok := t.(*types.ObjectType)
	if !ok || depth > 100 {
		return false, false
	}
	if obj.ClassMeta != nil {
		if info := obj.ClassMeta.MemberAccess[name]; info != nil && !info.IsStatic {
			return true, info.IsAbstract
		}
	}
	if _, own := obj.Props()[name]; own {
		return true, false
	}
	abstract = true
	for _, base := range obj.Bases() {
		if f, a := inheritedMember(base, name, depth+1); f {
			found, abstract = true, abstract && a
		}
	}
	return found, abstract
}

// noteAbstractMembers marks the abstract members of a class on its instance
// type.
func (c *Checker) noteAbstractMembers(body *parser.ClassBody, instance *types.ObjectType) {
	mark := func(key parser.Expression, abstract bool) {
		if !abstract || key == nil || instance.ClassMeta == nil {
			return
		}
		name := c.extractPropertyName(key)
		if computed, ok := key.(*parser.ComputedPropertyName); ok {
			if name, ok = c.tryExtractConstantComputedPropertyName(computed.Expr); !ok {
				return
			}
		}
		if info := instance.ClassMeta.MemberAccess[name]; info != nil {
			info.IsAbstract = true
		}
	}
	for _, sig := range body.MethodSigs {
		mark(sig.Key, sig.IsAbstract && !sig.IsStatic)
	}
	for _, m := range body.Methods {
		mark(m.Key, m.IsAbstract && !m.IsStatic)
	}
	for _, p := range body.Properties {
		mark(p.Key, p.IsAbstract && !p.IsStatic)
	}
}
