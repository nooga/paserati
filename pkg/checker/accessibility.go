package checker

import (
	"fmt"
	"strings"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// Accessibility of `private` and `protected` members, after tsc's
// checkPropertyAccessibilityAtLocation. Which classes enclose an access is
// read off the positions of class bodies, so classes nested in methods and
// classes that share a name are judged as written.

// classExtent is a class body of a file and the type of its instances.
type classExtent struct {
	start, end int
	instance   *types.ObjectType
}

// noteClassExtent records a class body for enclosingClasses. A class checked
// again (in a generic function, say) replaces its earlier entry.
func (c *Checker) noteClassExtent(body *parser.ClassBody, instance *types.ObjectType) {
	if body == nil || body.Token == nil {
		return
	}
	if c.classExtents == nil {
		c.classExtents = map[string][]classExtent{}
	}
	file := c.currentFilePath()
	entry := classExtent{body.Token.StartPos, body.EndPos, instance}
	for i, e := range c.classExtents[file] {
		if e.start == entry.start {
			c.classExtents[file][i] = entry
			return
		}
	}
	c.classExtents[file] = append(c.classExtents[file], entry)
}

// enclosingClasses lists the instance types of the classes whose bodies
// contain node, innermost first.
func (c *Checker) enclosingClasses(node parser.Node) []*types.ObjectType {
	tok := leftmostToken(node)
	if tok == nil {
		return nil
	}
	var found []classExtent
	for _, e := range c.classExtents[c.currentFilePath()] {
		if e.start <= tok.StartPos && tok.StartPos < e.end {
			i := len(found)
			for i > 0 && found[i-1].start < e.start {
				i--
			}
			found = append(found[:i], append([]classExtent{e}, found[i:]...)...)
		}
	}
	out := make([]*types.ObjectType, len(found))
	for i, e := range found {
		out[i] = e.instance
	}
	return out
}

// sameClass reports whether two types' metadata describe one class
// declaration (an instance and a constructor type, or two instantiations).
func sameClass(a, b *types.ClassMetadata) bool {
	if a == nil || b == nil {
		return false
	}
	if a == b {
		return true
	}
	fileA, startA, _, okA := classSite(a)
	fileB, startB, _, okB := classSite(b)
	if okA && okB {
		return fileA == fileB && startA == startB
	}
	return a.ClassName == b.ClassName
}

// hasClassBase reports whether t is the class meta describes or has it among
// its bases (tsc's hasBaseType).
func hasClassBase(t types.Type, meta *types.ClassMetadata, depth int) bool {
	if depth > 32 {
		return false
	}
	switch tt := types.ResolveBaseType(t).(type) {
	case *types.ObjectType:
		if sameClass(tt.ClassMeta, meta) {
			return true
		}
		for _, base := range tt.Bases() {
			if hasClassBase(base, meta, depth+1) {
				return true
			}
		}
	case *types.IntersectionType:
		for _, part := range tt.Types {
			if hasClassBase(part, meta, depth+1) {
				return true
			}
		}
	case *types.TypeParameterType:
		if tt.Parameter != nil && tt.Parameter.Constraint != nil {
			return hasClassBase(tt.Parameter.Constraint, meta, depth+1)
		}
	}
	return false
}

// memberDeclaration is a class that declares a member, and its access.
type memberDeclaration struct {
	meta *types.ClassMetadata
	info *types.MemberAccessInfo
}

// memberDeclarations finds the classes obj gets member name from: none when
// an interface or no class declares it, several when obj is a class extending
// an intersection (`extends Mix(A, B)`) whose parts declare it, or the
// constructor that stands for the intersection.
func memberDeclarations(obj *types.ObjectType, name string, depth int) []memberDeclaration {
	if obj == nil || depth > 32 {
		return nil
	}
	if obj.ClassMeta != nil {
		if info := obj.ClassMeta.GetMemberAccess(name); info != nil {
			return []memberDeclaration{{obj.ClassMeta, info}}
		}
	}
	var decls []memberDeclaration
	for _, base := range obj.Bases() {
		b, ok := types.ResolveBaseType(base).(*types.ObjectType)
		if !ok {
			continue
		}
		inherited, has := b.EffectiveProperty(name)
		if !has {
			continue
		}
		// An interface copies its bases' members, so one of another type is
		// its own. (Redeclaring a non-public member with the same type is
		// TS2430 already.)
		if own, copied := obj.Props()[name]; copied && obj.ClassMeta == nil && own != inherited {
			return nil
		}
		from := memberDeclarations(b, name, depth+1)
		if obj.ClassMeta == nil && len(obj.ConstructSigs()) == 0 {
			return from // an interface takes the first base's member
		}
		if len(from) == 0 {
			return nil
		}
		for _, d := range from {
			// The member of an intersection is public if any part's is.
			if d.info.AccessLevel == types.AccessPublic {
				return nil
			}
			decls = append(decls, d)
		}
	}
	return decls
}

// derivesFromAll reports whether t derives from every declaring class.
func derivesFromAll(t types.Type, decls []memberDeclaration) bool {
	for _, d := range decls {
		if !hasClassBase(t, d.meta, 0) {
			return false
		}
	}
	return true
}

// checkMemberAccessible reports an access at node to a private or protected
// member of obj from where it may not be used. object is the expression the
// member is read from, nil for a destructuring pattern; writing judges a
// get/set pair by its setter.
func (c *Checker) checkMemberAccessible(obj *types.ObjectType, name string, node parser.Node, object parser.Expression, writing bool) {
	if strings.HasPrefix(name, "#") {
		return // checkPrivateNameAccess judges private names
	}
	decls := memberDeclarations(obj, name, 0)
	if len(decls) == 0 {
		return
	}
	meta, info := decls[0].meta, decls[0].info
	c.notePrivateAccess(node, meta, name, info)
	level := info.AccessLevel
	if writing && info.HasSetterAccess {
		level = info.SetterAccessLevel
	}
	if level == types.AccessPublic {
		return
	}
	enclosing := c.enclosingClasses(node)
	if level == types.AccessPrivate {
		for _, class := range enclosing {
			if sameClass(class.ClassMeta, meta) {
				return
			}
		}
		c.addErrorWithCode(node, errors.TS2341, fmt.Sprintf("Property '%s' is private and only accessible within class '%s'.", name, meta.DisplayName()))
		return
	}

	if _, isSuper := object.(*parser.SuperExpression); isSuper {
		return
	}
	// The innermost enclosing class derived from the declaring one.
	var from *types.ObjectType
	for _, class := range enclosing {
		if derivesFromAll(class, decls) {
			from = class
			break
		}
	}
	if from == nil && !info.IsStatic {
		// A function with a `this: C` parameter has C's access.
		thisType := c.currentThisType
		if tp, ok := thisType.(*types.TypeParameterType); ok {
			thisType = c.baseConstraint(tp, 0)
		}
		if this, ok := thisType.(*types.ObjectType); ok && this.IsClassInstance() && derivesFromAll(this, decls) {
			from = this
		}
	}
	if from == nil {
		if ctx := c.currentClassContext; ctx != nil && len(enclosing) > 0 && ctx.IsSubclassOf(meta.SourceClassName) {
			return // the enclosing class's bases are not resolved yet
		}
		c.addErrorWithCode(node, errors.TS2445, fmt.Sprintf("Property '%s' is protected and only accessible within class '%s' and its subclasses.", name, meta.DisplayName()))
		return
	}
	if info.IsStatic || c.isThisExpression(object) || hasClassBase(obj, from.ClassMeta, 0) {
		return
	}
	c.addErrorWithCode(node, errors.TS2446, fmt.Sprintf("Property '%s' is protected and only accessible through an instance of class '%s'. This is an instance of class '%s'.", name, from.ClassMeta.DisplayName(), obj.String()))
}
