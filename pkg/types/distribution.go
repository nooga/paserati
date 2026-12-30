package types

import "maps"

// Distribution is how a distributive conditional type (its check type a naked
// type parameter) was instantiated while the parameter's argument was not
// known: `W<T["k"]>` with `W<T> = T extends string ? { s: T } : { o: T }`.
// Once T["k"] turns out to be a union each of its members instantiates Root on
// its own, which the instantiated parts no longer tell. As in tsc, the
// conditional keeps its root and the arguments, by parameter name.
type Distribution struct {
	Root *ConditionalType
	Args map[string]Type
}

// CheckArg is the argument Root's check type stands for.
func (d *Distribution) CheckArg() Type {
	return d.Args[d.Root.CheckType.(*TypeParameterType).Parameter.Name]
}

// WithCheckArg is d's arguments with arg for the parameter Root checks.
func (d *Distribution) WithCheckArg(arg Type) map[string]Type {
	args := maps.Clone(d.Args)
	args[d.Root.CheckType.(*TypeParameterType).Parameter.Name] = arg
	return args
}

// AwaitsArgument reports whether t, an argument, may still turn out to be a
// union.
func AwaitsArgument(t Type) bool {
	switch t.(type) {
	case *KeyofType, *IndexedAccessType, *ConditionalType, *TypeofType,
		*GenericTypeAliasForwardReference, *TypeAliasForwardReference, *ParameterizedForwardReferenceType:
		return true
	}
	return false
}

// Distribute is the Distribution of root, a conditional type, instantiated
// with args; nil if root is not distributive or its argument is known.
func Distribute(root *ConditionalType, args map[string]Type) *Distribution {
	tp, ok := root.CheckType.(*TypeParameterType)
	if !ok || tp.Parameter == nil {
		return nil
	}
	arg, ok := args[tp.Parameter.Name]
	if !ok || !AwaitsArgument(arg) {
		return nil
	}
	return &Distribution{Root: root, Args: maps.Clone(args)}
}

// substituteDistribution is ct's distribution with substitutions applied.
// Nothing is evaluated here: a type parameter ct checks that is replaced by
// anything but another one leaves a distribution to evaluate.
func (ct *ConditionalType) substituteDistribution(substitutions map[*TypeParameter]Type, memo map[*ObjectType]*ObjectType) *Distribution {
	root, args := ct, map[string]Type{}
	if d := ct.Distributed; d != nil {
		root = d.Root
		for name, a := range d.Args {
			args[name] = substituteTypeMemo(a, substitutions, memo)
		}
	} else {
		tp, ok := ct.CheckType.(*TypeParameterType)
		if !ok {
			return nil
		}
		arg, ok := substitutions[tp.Parameter]
		if !ok {
			return nil
		}
		if _, renamed := arg.(*TypeParameterType); renamed {
			return nil
		}
	}
	for p, t := range substitutions {
		if _, has := args[p.Name]; !has && MentionsTypeParameter(root, p) {
			args[p.Name] = t
		}
	}
	return &Distribution{Root: root, Args: args}
}
