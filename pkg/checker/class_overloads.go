package checker

import (
	"sort"

	"github.com/nooga/paserati/pkg/parser"
)

const (
	ovPrivate = 1 << iota
	ovProtected
	ovAbstract
)

type classOverloadDecl struct {
	node     parser.Node // where errors go (the name, or the constructor)
	pos      int
	flags    int
	optional bool
	hasBody  bool
	sig      *parser.MethodSignature
}

// checkClassOverloadAgreement is tsc's checkFlagAgreementBetweenOverloads and
// checkQuestionTokenAgreementBetweenOverloads for the methods and the
// constructor of a class: when a member has overloads, every declaration's
// accessibility (TS2385), abstractness (TS2512) and optionality (TS2386) must
// match the implementation's (or the first declaration's, without one).
func (c *Checker) checkClassOverloadAgreement(body *parser.ClassBody) {
	if !c.tscCompat || body == nil {
		return
	}
	groups := map[string][]classOverloadDecl{}
	var order []string
	add := func(key string, d classOverloadDecl) {
		if _, ok := groups[key]; !ok {
			order = append(order, key)
		}
		groups[key] = append(groups[key], d)
	}
	flags := func(priv, prot, abs bool) int {
		f := 0
		if priv {
			f |= ovPrivate
		}
		if prot {
			f |= ovProtected
		}
		if abs {
			f |= ovAbstract
		}
		return f
	}
	memberKey := func(key parser.Expression, static bool) (string, bool) {
		name, ok := getMethodKeyString(key)
		if !ok {
			return "", false
		}
		if static {
			return "s:" + name, true
		}
		return "i:" + name, true
	}
	for _, m := range body.Methods {
		if m == nil || m.Value == nil {
			continue
		}
		switch m.Kind {
		case "constructor":
			add("ctor", classOverloadDecl{node: m, pos: parser.GetTokenFromNode(m).StartPos, flags: flags(m.IsPrivate, m.IsProtected, false), hasBody: m.Value.Body != nil})
		case "method":
			if k, ok := memberKey(m.Key, m.IsStatic); ok {
				add(k, classOverloadDecl{node: m.Key, pos: parser.GetTokenFromNode(m).StartPos, flags: flags(m.IsPrivate, m.IsProtected, m.IsAbstract), hasBody: m.Value.Body != nil})
			}
		}
	}
	for _, s := range body.MethodSigs {
		if s == nil || s.Kind != "method" {
			continue
		}
		if k, ok := memberKey(s.Key, s.IsStatic); ok {
			add(k, classOverloadDecl{node: s.Key, pos: parser.GetTokenFromNode(s).StartPos, flags: flags(s.IsPrivate, s.IsProtected, s.IsAbstract), optional: s.Optional, hasBody: s.HasBody, sig: s})
		}
	}
	for _, s := range body.ConstructorSigs {
		if s == nil {
			continue
		}
		add("ctor", classOverloadDecl{node: s, pos: parser.GetTokenFromNode(s).StartPos, flags: flags(s.IsPrivate, s.IsProtected, false)})
	}
	for _, key := range order {
		decls := groups[key]
		sort.SliceStable(decls, func(i, j int) bool { return decls[i].pos < decls[j].pos })
		hasOverloads := false
		canonical := decls[0]
		foundImpl := false
		some, all := 0, ovPrivate|ovProtected|ovAbstract
		someOpt, allOpt := false, true
		for _, d := range decls {
			if !d.hasBody {
				hasOverloads = true
			} else if !foundImpl {
				canonical, foundImpl = d, true
			}
			some |= d.flags
			all &= d.flags
			someOpt = someOpt || d.optional
			allOpt = allOpt && d.optional
		}
		// Declarations of an abstract method separated by another member
		// (reportImplementationExpectedError).
		for i := 1; i < len(decls); i++ {
			prev := decls[i-1]
			if prev.sig == nil || !prev.sig.IsAbstract || decls[i].hasBody && foundImpl {
				continue
			}
			if next := nextClassMemberAfter(body, prev.sig); next != nil && parser.GetTokenFromNode(next).StartPos != decls[i].pos {
				c.addErrorWithCode(prev.node, "TS2516", "All declarations of an abstract method must be consecutive.")
			}
		}
		if !hasOverloads {
			continue
		}
		if some != all {
			for _, d := range decls {
				dev := d.flags ^ canonical.flags
				if dev&(ovPrivate|ovProtected) != 0 {
					c.addErrorWithCode(d.node, "TS2385", "Overload signatures must all be public, private or protected.")
				} else if dev&ovAbstract != 0 {
					c.addErrorWithCode(d.node, "TS2512", "Overload signatures must all be abstract or non-abstract.")
				}
			}
		}
		if someOpt != allOpt {
			for _, d := range decls {
				if d.optional != canonical.optional {
					c.addErrorWithCode(d.node, "TS2386", "Overload signatures must all be optional or required.")
				}
			}
		}
	}
}
