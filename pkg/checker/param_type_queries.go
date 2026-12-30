package checker

import (
	"slices"

	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// signatureScope is the scope the annotations of one signature resolve in. In
// tsc a type query there may name the signature's own parameters
// (`(a: X, b: typeof a) => typeof b`), before any outer variable of the name.
type signatureScope struct {
	c   *Checker
	env *Environment
	// queried is set when an annotation does name a parameter: env is then a
	// scope of its own, and define records each parameter's type in it.
	queried bool
}

// newSignatureScope returns the scope for annotations written where env is
// current, in a signature with the given parameter names.
func (c *Checker) newSignatureScope(env *Environment, names []string, annotations ...[]parser.Expression) *signatureScope {
	s := &signatureScope{c: c, env: env}
	if len(names) == 0 {
		return s
	}
	for _, list := range annotations {
		for _, a := range list {
			if typeQueriesName(a, names) {
				s.env, s.queried = NewEnclosedEnvironment(env), true
				return s
			}
		}
	}
	return s
}

// functionSignatureScope is newSignatureScope for a function's parameters.
func (c *Checker) functionSignatureScope(env *Environment, params []*parser.Parameter, rest *parser.RestParameter, returnType parser.Expression) *signatureScope {
	names := make([]string, 0, len(params)+1)
	annotations := make([]parser.Expression, 0, len(params)+2)
	for _, p := range params {
		if p == nil {
			continue
		}
		if p.Name != nil && !p.IsThis {
			names = append(names, p.Name.Value)
		}
		annotations = append(annotations, p.TypeAnnotation)
	}
	if rest != nil {
		if rest.Name != nil {
			names = append(names, rest.Name.Value)
		}
		annotations = append(annotations, rest.TypeAnnotation)
	}
	return c.newSignatureScope(env, names, append(annotations, returnType))
}

// define records the resolved type of the parameter name.
func (s *signatureScope) define(name string, t types.Type, optional bool) {
	if !s.queried || name == "" || t == nil {
		return
	}
	if optional && s.c.rel.StrictNullChecks {
		t = types.NewUnionType(t, types.Undefined)
	}
	s.env.Define(name, t, false)
}

// defineParam is define for a function's parameter.
func (s *signatureScope) defineParam(p *parser.Parameter, t types.Type) {
	if p != nil && p.Name != nil && !p.IsThis {
		s.define(p.Name.Value, t, p.Optional)
	}
}

// defineRest is define for a function's rest parameter.
func (s *signatureScope) defineRest(p *parser.RestParameter, t types.Type) {
	if p != nil && p.Name != nil {
		s.define(p.Name.Value, t, false)
	}
}

// defineAt is define for the i-th of a signature type's parameters; optional
// may be shorter than names.
func (s *signatureScope) defineAt(names []string, optional []bool, i int, t types.Type) {
	if i < len(names) {
		s.define(names[i], t, i < len(optional) && optional[i])
	}
}

// definedFunctionScope is the scope of fn's annotation, which is resolved
// apart from its parameters', with those defined.
func (c *Checker) definedFunctionScope(fn *parser.FunctionLiteral, annotation parser.Expression) *signatureScope {
	s := c.functionSignatureScope(c.env, fn.Parameters, nil, annotation)
	if s.queried {
		for _, p := range fn.Parameters {
			if p != nil && p.TypeAnnotation != nil {
				s.defineParam(p, s.resolve(p.TypeAnnotation))
			}
		}
	}
	return s
}

// resolve resolves an annotation of the signature.
func (s *signatureScope) resolve(annotation parser.Expression) types.Type {
	saved := s.c.env
	s.c.env = s.env
	defer func() { s.c.env = saved }()
	return s.c.resolveTypeAnnotation(annotation)
}

// typeQueriesName reports whether the type expression e has a type query of
// one of names.
func typeQueriesName(e parser.Expression, names []string) bool {
	anyOf := func(es ...parser.Expression) bool {
		for _, x := range es {
			if x != nil && typeQueriesName(x, names) {
				return true
			}
		}
		return false
	}
	switch n := e.(type) {
	case *parser.TypeofTypeExpression:
		if len(n.Path) > 0 {
			return slices.Contains(names, n.Path[0])
		}
		return n.Import == nil && slices.Contains(names, n.Identifier)
	case *parser.UnionTypeExpression:
		return anyOf(n.Left, n.Right)
	case *parser.IntersectionTypeExpression:
		return anyOf(n.Left, n.Right)
	case *parser.ArrayTypeExpression:
		return anyOf(n.ElementType)
	case *parser.TupleTypeExpression:
		return anyOf(n.RestElement) || anyOf(n.ElementTypes...) || anyOf(n.Trailing...)
	case *parser.ReadonlyTypeExpression:
		return anyOf(n.Type)
	case *parser.KeyofTypeExpression:
		return anyOf(n.Type)
	case *parser.TypePredicateExpression:
		return anyOf(n.Type)
	case *parser.GenericTypeRef:
		return anyOf(n.TypeArguments...)
	case *parser.IndexedAccessTypeExpression:
		return anyOf(n.ObjectType, n.IndexType)
	case *parser.ConditionalTypeExpression:
		return anyOf(n.CheckType, n.ExtendsType, n.TrueType, n.FalseType)
	case *parser.MappedTypeExpression:
		return anyOf(n.ConstraintType, n.ValueType, n.NameType)
	case *parser.FunctionTypeExpression:
		return anyOf(n.RestParameter, n.ThisType, n.ReturnType) || anyOf(n.Parameters...)
	case *parser.ConstructorTypeExpression:
		return anyOf(n.RestParameter, n.ReturnType) || anyOf(n.Parameters...)
	case *parser.ObjectTypeExpression:
		for _, p := range n.Properties {
			if anyOf(p.Type, p.ReturnType, p.KeyType, p.ValueType) || anyOf(p.Parameters...) {
				return true
			}
		}
	}
	return false
}
