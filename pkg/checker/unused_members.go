package checker

import (
	"fmt"
	"strings"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/lexer"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// The private members a class never uses. Which member `x.name` reads depends
// on the type of x, so the checker notes the private members it finds while it
// checks accessibility; the walk adds how each was used.

// privateMember identifies a private member by its class body.
type privateMember struct {
	class  int // where the body begins
	name   string
	static bool
}

// notePrivateAccess records that node names a private member.
func (c *Checker) notePrivateAccess(node parser.Node, meta *types.ClassMetadata, name string, info *types.MemberAccessInfo) {
	if !c.noUnusedLocals || info == nil || info.AccessLevel != types.AccessPrivate && !(info.HasSetterAccess && info.SetterAccessLevel == types.AccessPrivate) {
		return
	}
	file, start, _, ok := classSite(meta)
	token := parser.GetTokenFromNode(node)
	if !ok || file != c.currentFilePath() || token == nil {
		return
	}
	if c.privateAccesses == nil {
		c.privateAccesses = map[int]privateMember{}
	}
	c.privateAccesses[token.StartPos] = privateMember{start, name, info.IsStatic}
}

// typeForUnusedMembers types the object of a member access whose own type is
// known from narrowing, for privateAccess.
func (c *Checker) typeForUnusedMembers(object parser.Expression) {
	if c.noUnusedLocals && object.GetComputedType() == nil {
		c.visit(object)
	}
}

// privateNameUse is the member a private name (`#x`) at token refers to.
func (c *Checker) privateNameUse(token *lexer.Token, name string) (privateMember, bool) {
	if c.program == nil || token == nil {
		return privateMember{}, false
	}
	body := c.program.PrivateNameDecls[token]
	if body == nil || body.Token == nil {
		return privateMember{}, false
	}
	return privateMember{class: body.Token.StartPos, name: name}, true
}

// privateAccess is the private member that property reads off a value of type
// t, as the checker noted it or, where it does not check accessibility (an
// element access, an optional chain), by looking t up.
func (c *Checker) privateAccess(property parser.Node, t types.Type, name string) (privateMember, bool) {
	if property != nil {
		token := parser.GetTokenFromNode(property)
		if strings.HasPrefix(name, "#") {
			return c.privateNameUse(token, name)
		}
		if m, ok := c.privateAccesses[token.StartPos]; ok {
			return m, true
		}
	}
	if tp, ok := t.(*types.TypeParameterType); ok {
		t = c.baseConstraint(tp, 0)
	}
	if union, ok := t.(*types.UnionType); ok {
		for _, member := range union.Types {
			if m, ok := c.privateAccess(nil, member, name); ok {
				return m, true
			}
		}
	}
	if obj, ok := t.(*types.ObjectType); ok {
		decls := memberDeclarations(obj, name, 0)
		if file, start, _, ok := classSite(obj.ClassMeta); ok && len(decls) == 0 && strings.HasPrefix(name, "[") && file == c.currentFilePath() {
			return privateMember{start, name, obj.IsClassConstructor()}, true // named by a symbol
		}
		for _, d := range decls {
			if file, start, _, ok := classSite(d.meta); ok && file == c.currentFilePath() && d.info.AccessLevel == types.AccessPrivate {
				return privateMember{start, name, d.info.IsStatic}, true
			}
		}
	}
	return privateMember{}, false
}

// memberUses are the private members of a file's classes and their uses.
type memberUses struct {
	used map[privateMember]bool
	// writes are the members only written to, which a setter makes uses.
	writes map[privateMember]bool
	// inFunction is the class member whose own body is being visited, not
	// that of a function inside it.
	inFunction *classMemberDecl
	byFunction map[parser.Node]*classMemberDecl
}

// classMemberDecl is a member that is private, or a private parameter property.
type classMemberDecl struct {
	member    privateMember
	key       parser.Node
	label     string
	property  bool // a parameter property
	setter    bool
	reported  bool // private, and not the setter of a getter
	className *usedName
}

func (m *memberUses) use(member privateMember, ok bool) {
	if !ok {
		return
	}
	if m.used == nil {
		m.used = map[privateMember]bool{}
	}
	m.used[member] = true
}

// useAt uses the private member the key of a destructuring pattern reads; self
// says that the pattern destructures `this`.
func (m *memberUses) useAt(c *Checker, key parser.Node, self bool) {
	if token := parser.GetTokenFromNode(key); token != nil {
		member, ok := c.privateAccesses[token.StartPos]
		if self && m.inFunction != nil && m.inFunction.member == member {
			return // a method reading itself
		}
		m.use(member, ok)
	}
}

// usePattern uses the private members a declaration destructures.
func (m *memberUses) usePattern(c *Checker, pattern parser.Node) {
	parts, _, _ := patternParts(pattern)
	for _, part := range parts {
		if part.target != nil {
			m.useAt(c, part.start, false)
			m.usePattern(c, withoutDefault(part.target))
		}
	}
}

// enterFunction says that a function is being visited and returns what was
// before.
func (m *memberUses) enterFunction(fn parser.Node) *classMemberDecl {
	outer := m.inFunction
	m.inFunction = m.byFunction[fn]
	return outer
}

// memberName is the name of a class member or of the property an element
// access reads: for a computed name its literal value or, as with a symbol,
// the expression itself.
func memberName(key parser.Node) string {
	switch k := key.(type) {
	case *parser.Identifier:
		return k.Value
	case *parser.PrivateIdentifier:
		return k.Value
	case *parser.StringLiteral:
		return k.Value
	case *parser.NumberLiteral:
		return k.Token.Literal
	case *parser.ComputedPropertyName:
		names := elementNames(k.Expr)
		if len(names) == 1 {
			return names[0]
		}
	}
	return ""
}

// elementNames lists the properties that obj[index] may read.
func elementNames(index parser.Expression) []string {
	switch k := index.(type) {
	case *parser.StringLiteral:
		return []string{k.Value}
	case *parser.NumberLiteral:
		return []string{k.Token.Literal}
	}
	var names []string
	members := []types.Type{index.GetComputedType()}
	if union, ok := members[0].(*types.UnionType); ok {
		members = union.Types
	}
	for _, t := range members {
		if lit, ok := t.(*types.LiteralType); ok {
			names = append(names, lit.Value.ToString())
		}
	}
	if len(names) == 0 {
		switch index.(type) {
		case *parser.Identifier, *parser.MemberExpression:
			names = append(names, "["+index.String()+"]")
		}
	}
	return names
}

// memberKey names a class member for its overloads, "" for a name that is not
// known.
func memberKey(key parser.Node, static bool) string {
	name := memberName(key)
	if name != "" && static {
		return "static " + name
	}
	return name
}

// declareClass lists the private members of a class.
func (m *memberUses) declareClass(c *Checker, body *parser.ClassBody, of *usedName) []*classMemberDecl {
	if m.byFunction == nil {
		m.byFunction = map[parser.Node]*classMemberDecl{}
	}
	var members []*classMemberDecl
	getters := map[string]bool{}
	for _, method := range body.Methods {
		if method != nil && method.Kind == "getter" {
			getters[memberKey(method.Key, method.IsStatic)] = true
		}
	}
	add := func(key parser.Node, static, private bool) *classMemberDecl {
		name := memberName(key)
		if name == "" {
			return nil
		}
		hash := strings.HasPrefix(name, "#")
		d := &classMemberDecl{
			member:    privateMember{class: tokenPos(body.Token), name: name, static: static && !hash},
			key:       key,
			label:     name,
			reported:  private || hash,
			className: of,
		}
		if k, computed := key.(*parser.ComputedPropertyName); computed {
			d.label = "[" + k.Expr.String() + "]"
			if lit, ok := k.Expr.(*parser.StringLiteral); ok {
				d.label = `["` + lit.Value + `"]`
			}
		} else if lit, ok := key.(*parser.StringLiteral); ok {
			d.label = `"` + lit.Value + `"`
		}
		members = append(members, d)
		return d
	}
	for _, sig := range body.MethodSigs {
		if sig != nil {
			add(sig.Key, sig.IsStatic, sig.IsPrivate)
		}
	}
	for _, method := range body.Methods {
		if method == nil || method.Value == nil {
			continue
		}
		if method.Kind == "constructor" {
			params := method.Value.Parameters
			if method.Value.LoweredParams != nil {
				params = method.Value.LoweredParams
			}
			for _, p := range params {
				if p != nil && p.IsPrivate && p.Name != nil {
					if d := add(p.Name, false, true); d != nil {
						d.property = true
					}
				}
			}
			continue
		}
		d := add(method.Key, method.IsStatic, method.IsPrivate)
		if d == nil {
			continue
		}
		m.byFunction[method.Value] = d
		if method.Kind == "setter" {
			d.setter = true
			if getters[memberKey(method.Key, method.IsStatic)] {
				d.reported = false
			}
		}
	}
	for _, p := range body.Properties {
		if p != nil && !p.IsDeclare && !p.FromThisAssignment && c.parameterProperties[p] == nil {
			add(p.Key, p.IsStatic, p.IsPrivate)
		}
	}
	return members
}

// reportMembers reports the members of a class nothing uses (tsc's
// checkUnusedClassMembers).
func (w *unusedWalk) reportMembers(members []*classMemberDecl) {
	setters := map[privateMember]bool{}
	for _, d := range members {
		if d.setter {
			setters[d.member] = true
		}
	}
	for _, d := range members {
		if !d.reported || w.members.used[d.member] || setters[d.member] && w.members.writes[d.member] {
			continue
		}
		if d.property {
			w.report(d.key, unusedLocal, errors.TS6138, fmt.Sprintf("Property '%s' is declared but its value is never read.", d.label))
			continue
		}
		if key, ok := d.key.(*parser.ComputedPropertyName); ok {
			w.reportBefore(key.Expr, '[', unusedLocal, errors.TS6133, fmt.Sprintf(neverRead, d.label))
			continue
		}
		w.report(d.key, unusedLocal, errors.TS6133, fmt.Sprintf(neverRead, d.label))
	}
}

// member visits `object.property`, which write says is only written to.
func (w *unusedWalk) member(object, property parser.Expression, write bool) {
	w.visit(object)
	id, ok := property.(*parser.Identifier)
	if !ok {
		w.propertyName(property)
		return
	}
	w.access(object, id, id.Value, write)
}

// element visits `object[index]`.
func (w *unusedWalk) element(object, index parser.Expression, write bool) {
	w.visit(object)
	w.visit(index)
	if !isNilNode(index) {
		for _, name := range elementNames(index) {
			w.access(object, nil, name, write)
		}
	}
}

func (w *unusedWalk) access(object parser.Expression, property parser.Node, name string, write bool) {
	if !w.c.noUnusedLocals || isNilNode(object) {
		return
	}
	member, ok := w.c.privateAccess(property, object.GetComputedType(), name)
	if id, named := object.(*parser.Identifier); named && !ok {
		// A class has no type yet for its own static initializers.
		if class := w.use(id.Value, valueMeaning, false); class != nil && class.classBody != 0 {
			member, ok = privateMember{class.classBody, name, true}, true
		}
	}
	if !ok {
		return
	}
	if write {
		if w.members.writes == nil {
			w.members.writes = map[privateMember]bool{}
		}
		w.members.writes[member] = true
		return
	}
	if in := w.members.inFunction; in != nil && in.member == member && w.isOwnClass(object, in) {
		return // a method calling itself
	}
	w.members.use(member, true)
}

// isOwnClass is tsc's isSelfTypeAccess: object is `this` or the class itself.
func (w *unusedWalk) isOwnClass(object parser.Expression, in *classMemberDecl) bool {
	for {
		switch n := object.(type) {
		case *parser.ThisExpression:
			return true
		case *parser.Identifier:
			return in.className != nil && w.use(n.Value, valueMeaning, false) == in.className
		case *parser.MemberExpression:
			object = n.Object
		default:
			return false
		}
	}
}

func (w *unusedWalk) reportInfer(n *parser.InferTypeExpression) {
	w.report(n, unusedParameter, errors.TS6133, fmt.Sprintf(neverRead, n.TypeParameter))
}
