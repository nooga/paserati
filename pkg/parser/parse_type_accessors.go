package parser

import "github.com/nooga/paserati/pkg/lexer"

// `get x(): T` and `set x(v: U)` in an interface or type literal.

type typeAccessorKind int

const (
	notAccessor typeAccessorKind = iota
	getAccessor
	setAccessor
)

// takeTypeAccessor consumes a leading `get` or `set` that is a modifier rather
// than the member's own name (`get: T`, `get?: T`, `get(): T`, ...).
func (p *Parser) takeTypeAccessor() typeAccessorKind {
	kind := notAccessor
	switch p.curToken.Type {
	case lexer.GET:
		kind = getAccessor
	case lexer.SET:
		kind = setAccessor
	case lexer.IDENT:
		switch {
		case p.curToken.HasEscape:
		case p.curToken.Literal == "get":
			kind = getAccessor
		case p.curToken.Literal == "set":
			kind = setAccessor
		}
	}
	if kind == notAccessor {
		return notAccessor
	}
	switch p.peekToken.Type {
	case lexer.LPAREN, lexer.LT, lexer.COLON, lexer.QUESTION, lexer.SEMICOLON, lexer.COMMA, lexer.RBRACE, lexer.EOF:
		return notAccessor
	}
	p.nextToken()
	return kind
}

// accessorPropertyType is the type an accessor with the signature sig gives
// its property: what a getter returns, or what a setter takes. nil is any.
func accessorPropertyType(kind typeAccessorKind, sig Expression) Expression {
	fn, ok := sig.(*FunctionTypeExpression)
	if !ok {
		return sig
	}
	if kind == getAccessor {
		return fn.ReturnType
	}
	if len(fn.Parameters) > 0 {
		return fn.Parameters[0]
	}
	return nil
}

// pairTypeAccessors joins each setter in members to the getter of the same
// name, as that property's WriteType. A getter alone is read-only.
func pairTypeAccessors[M any](members []M, view func(M) (kind typeAccessorKind, name string, typ Expression), pair func(getter M, write Expression)) []M {
	getters := map[string]M{}
	for _, m := range members {
		if kind, name, _ := view(m); kind == getAccessor {
			getters[name] = m
		}
	}
	if len(getters) == 0 {
		return members
	}
	kept := make([]M, 0, len(members))
	for _, m := range members {
		if kind, name, typ := view(m); kind == setAccessor {
			if getter, ok := getters[name]; ok {
				pair(getter, typ)
				continue
			}
		}
		kept = append(kept, m)
	}
	return kept
}

func pairInterfaceAccessors(members []*InterfaceProperty) []*InterfaceProperty {
	return pairTypeAccessors(members, func(m *InterfaceProperty) (typeAccessorKind, string, Expression) {
		return m.accessor, typeMemberName(m.Name, m.ComputedName), m.Type
	}, func(getter *InterfaceProperty, write Expression) {
		getter.WriteType, getter.Readonly = write, false
	})
}

func pairObjectTypeAccessors(members []*ObjectTypeProperty) []*ObjectTypeProperty {
	return pairTypeAccessors(members, func(m *ObjectTypeProperty) (typeAccessorKind, string, Expression) {
		return m.accessor, typeMemberName(m.Name, m.ComputedName), m.Type
	}, func(getter *ObjectTypeProperty, write Expression) {
		getter.WriteType, getter.Readonly = write, false
	})
}

func typeMemberName(name *Identifier, computed Expression) string {
	if name != nil {
		return name.Value
	}
	if computed != nil {
		return "[" + computed.String() + "]"
	}
	return ""
}
