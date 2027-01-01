package checker

import (
	"slices"

	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// A conditional type over a `typeof` query, `type User = z.infer<typeof
// User>`, is declared before the binding it asks about and stays a
// conditional in the hoisted declarations that name it. Once Pass 2 has the
// bindings in place, settleHoistedQueries evaluates them in the declarations
// of the program, so bodies and calls see the type they mean.

type querySettler struct {
	c *Checker
	// seen are the objects settled so far; nil leaves objects alone.
	seen map[*types.ObjectType]bool
}

// settleHoistedQueries evaluates, in place, the conditionals over `typeof`
// that the signatures and members of top-level declarations hold.
func (c *Checker) settleHoistedQueries(env *Environment, statements []parser.Statement) {
	if !c.deferredQueries {
		return
	}
	s := &querySettler{c: c, seen: map[*types.ObjectType]bool{}}
	for _, stmt := range statements {
		var name *parser.Identifier
		switch d := exportedDeclaration(stmt).(type) {
		case *parser.TypeAliasStatement:
			name = d.Name
		case *parser.InterfaceDeclaration:
			name = d.Name
		case *parser.ExpressionStatement:
			if fn, ok := d.Expression.(*parser.FunctionLiteral); ok {
				name = fn.Name
			}
		case *parser.LetStatement, *parser.ConstStatement, *parser.VarStatement:
			declarators, _, _ := varLikeDeclarationParts(d)
			for _, v := range declarators {
				if v.TypeAnnotation != nil && v.Name != nil {
					s.binding(env, v.Name.Value)
					// The name keeps the declared type (declaredVarType).
					if t := v.Name.GetComputedType(); t != nil {
						if settled := s.settle(t, 0); settled != t {
							v.Name.SetComputedType(settled)
						}
					}
				}
			}
		}
		if name == nil {
			continue
		}
		if t, ok := env.typeAliases[name.Value]; ok {
			if settled := s.settle(t, 0); settled != t {
				env.typeAliases[name.Value] = settled
			}
		}
		s.binding(env, name.Value)
	}
}

// binding settles the type of a top-level value.
func (s *querySettler) binding(env *Environment, name string) {
	if sym, ok := env.symbols[name]; ok {
		if settled := s.settle(sym.Type, 0); settled != sym.Type {
			env.Update(name, settled)
		}
	}
}

func exportedDeclaration(stmt parser.Statement) parser.Statement {
	if exp, ok := stmt.(*parser.ExportNamedDeclaration); ok && exp.Declaration != nil {
		return exp.Declaration
	}
	return stmt
}

// settle is t with its deferred queries evaluated, t itself when there are
// none or they cannot be answered yet. Objects are changed in place.
func (s *querySettler) settle(t types.Type, depth int) types.Type {
	if t == nil || depth > 8 {
		return t
	}
	next := func(u types.Type) types.Type { return s.settle(u, depth+1) }
	switch tt := t.(type) {
	case *types.TypeofType:
		// any is a binding whose initializer could not be checked yet.
		if r := s.c.resolveTypeofTypeIfNeeded(tt); r != nil && r != types.Any {
			return r
		}
	case *types.ConditionalType:
		if resumed, ok := s.c.resumeDistribution(tt, next); ok {
			return s.c.settleType(resumed)
		}
		check, extends := next(tt.CheckType), next(tt.ExtendsType)
		if check == tt.CheckType && extends == tt.ExtendsType {
			return t
		}
		if r := s.c.computeConditionalType(check, extends, next(tt.TrueType), next(tt.FalseType)); r != nil {
			return s.c.settleType(r)
		}
	case *types.IndexedAccessType:
		if obj := next(tt.ObjectType); obj != tt.ObjectType {
			if r := s.c.computeIndexedAccessType(obj, next(tt.IndexType)); r != nil {
				return r
			}
		}
	case *types.KeyofType:
		if operand := next(tt.OperandType); operand != tt.OperandType {
			return s.c.computeKeyofType(operand)
		}
	case *types.ArrayType:
		if e := next(tt.ElementType); e != tt.ElementType {
			return &types.ArrayType{ElementType: e}
		}
	case *types.ReadonlyType:
		if e := next(tt.InnerType); e != tt.InnerType {
			return types.NewReadonlyType(e)
		}
	case *types.UnionType:
		if members, changed := s.all(tt.Types, depth); changed {
			return types.NewUnionType(members...)
		}
	case *types.IntersectionType:
		if members, changed := s.all(tt.Types, depth); changed {
			return types.NewIntersectionType(members...)
		}
	case *types.TupleType:
		if elements, changed := s.all(tt.ElementTypes, depth); changed && tt.Variadic == nil {
			cp := *tt
			cp.ElementTypes = elements
			return &cp
		}
	case *types.InstantiatedType:
		if args, changed := s.all(tt.TypeArguments, depth); changed {
			return &types.InstantiatedType{Generic: tt.Generic, TypeArguments: args}
		}
	case *types.ObjectType:
		s.object(tt, depth)
	}
	return t
}

func (s *querySettler) all(ts []types.Type, depth int) ([]types.Type, bool) {
	out := slices.Clone(ts)
	changed := false
	for i, t := range ts {
		out[i] = s.settle(t, depth+1)
		changed = changed || out[i] != t
	}
	return out, changed
}

// object settles the members a declaration wrote. An instantiation's are its
// generic's.
func (s *querySettler) object(obj *types.ObjectType, depth int) {
	if s.seen == nil || s.seen[obj] || obj.Instantiates != nil {
		return
	}
	if _, _, lazy := obj.LazySource(); lazy {
		return
	}
	s.seen[obj] = true
	for _, name := range obj.PropertyNames() {
		p := obj.Props()[name]
		if named, ok := p.(*types.ObjectType); ok && (named.IsInterface || named.ClassMeta != nil) {
			continue // settled with its own declaration
		}
		if settled := s.settle(p, depth+1); settled != p {
			obj.SetProperty(name, settled)
		}
	}
	for _, sigs := range [][]*types.Signature{obj.CallSigs(), obj.ConstructSigs()} {
		for _, sig := range sigs {
			if sig == nil {
				continue
			}
			for _, tp := range sig.TypeParameters {
				if tp != nil {
					tp.Constraint = s.settle(tp.Constraint, depth+1)
					tp.Default = s.settle(tp.Default, depth+1)
				}
			}
			// In place: a default typed later is written to this very list.
			if settled, changed := s.all(sig.ParameterTypes, depth); changed {
				copy(sig.ParameterTypes, settled)
			}
			sig.ReturnType = s.settle(sig.ReturnType, depth+1)
			sig.RestParameterType = s.settle(sig.RestParameterType, depth+1)
		}
	}
}
