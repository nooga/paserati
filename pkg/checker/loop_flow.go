package checker

import (
	"strings"

	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// This file models where control goes at the end of a loop body: into the
// update of a for statement or the condition of a do statement, which join the
// end of the body with every `continue`, and out of the loop, which joins the
// condition being false with every `break`.

// flowPoint holds the types references had at one point of a loop: those that
// something between that point and the loop's surroundings narrowed or
// assigned.
type flowPoint map[string]types.Type

// jumpTarget is a statement a break or a continue may leave: a loop, a switch,
// or a try statement whose finally block runs on the way out.
type jumpTarget struct {
	label     string
	isLoop    bool
	isFor     bool
	isTry     bool
	finalizer []string // what the finally block of a try statement writes

	base      *Environment           // the scope around the loop
	head      *Environment           // the scope of a for statement's own declarations
	body      *parser.BlockStatement // the loop's body
	end       flowPoint              // at the end of the body
	exit      flowPoint              // where a do statement's condition is false
	back      flowPoint              // where control goes back to the head
	breaks    []flowPoint
	continues []flowPoint
}

// withJumpTarget runs fn with t as the innermost jump target.
func (c *Checker) withJumpTarget(t *jumpTarget, fn func()) {
	c.jumpTargets = append(c.jumpTargets, t)
	fn()
	c.jumpTargets = c.jumpTargets[:len(c.jumpTargets)-1]
}

// newLoopTarget is the jump target of a loop about to be checked in the
// current scope.
func (c *Checker) newLoopTarget(loop parser.Node) *jumpTarget {
	_, isFor := loop.(*parser.ForStatement)
	return &jumpTarget{isLoop: true, isFor: isFor, base: c.env, label: c.loopLabels[loop], body: loopBody(loop)}
}

// loopTarget is the innermost loop being checked, or nil.
func (c *Checker) loopTarget() *jumpTarget {
	for i := len(c.jumpTargets) - 1; i >= 0; i-- {
		if c.jumpTargets[i].isLoop {
			return c.jumpTargets[i]
		}
	}
	return nil
}

// noteJump records the types at a break or continue with the loop it is for.
func (c *Checker) noteJump(label *parser.Identifier, isContinue bool) {
	var finalizers []string
	for i := len(c.jumpTargets) - 1; i >= 0; i-- {
		t := c.jumpTargets[i]
		switch {
		case t.isTry:
			finalizers = append(finalizers, t.finalizer...)
			continue
		case label != nil && t.label != label.Value, isContinue && !t.isLoop:
			continue
		case !t.isLoop:
			return // breaks out of a switch
		case isContinue && label != nil && t.isFor:
			// In tsc's flow graph a labelled continue goes to the head of a
			// for statement, not through its update.
			return
		}
		p := c.flowPointIn(t, !isContinue)
		for _, key := range finalizers {
			if declared := c.declaredTypeOfRef(key); declared != nil {
				p[key] = declared
			}
		}
		if isContinue {
			t.continues = append(t.continues, p)
		} else {
			t.breaks = append(t.breaks, p)
		}
		return
	}
}

// noteBodyEnd records the types at the end of body, when it is the body of the
// loop being checked.
func (c *Checker) noteBodyEnd(body *parser.BlockStatement) {
	if t := c.loopTarget(); t != nil && t.body == body {
		t.end = c.flowPointIn(t, false)
	}
}

// flowPointIn is what the scopes between the current one and the loop t's
// surroundings hold for the references declared outside the body, and with
// leaving set, for those declared outside the loop.
func (c *Checker) flowPointIn(t *jumpTarget, leaving bool) flowPoint {
	p := flowPoint{}
	for e := c.env; e != nil && e != t.base; e = e.outer {
		for name, scope := range c.flowNarrowOverlayEnv {
			if scope != e {
				continue
			}
			if _, seen := p[name]; seen {
				continue
			}
			if live, ok := c.overlayFor(name); ok {
				p[name] = live
			}
		}
		if e.declares && (e != t.head || leaving) {
			// What was found for these names so far is about the variables
			// this scope declares.
			for key := range p {
				if _, own := e.symbols[refRoot(key)]; own {
					delete(p, key)
				}
			}
			for key, narrowed := range e.narrowings {
				if _, own := e.symbols[refRoot(key)]; !own {
					c.addNarrowing(p, key, narrowed)
				}
			}
			continue
		}
		for name, info := range e.symbols {
			if _, seen := p[name]; !seen && info.Type != nil {
				p[name] = info.Type
			}
		}
		for key, narrowed := range e.narrowings {
			c.addNarrowing(p, key, narrowed)
		}
	}
	return p
}

// addNarrowing adds what a scope holds for a member chain to p, unless an
// inner scope said more.
func (c *Checker) addNarrowing(p flowPoint, key string, narrowed types.Type) {
	if isNarrowingMarker(narrowed) {
		return
	}
	if ref, excluded := strings.CutSuffix(key, "__complement"); excluded {
		declared := c.resolveMemberExpressionOriginalType(ref)
		if declared == nil {
			return
		}
		key, narrowed = ref, c.subtractTypeFromUnion(declared, narrowed)
	}
	if _, seen := p[key]; !seen && narrowed != nil {
		p[key] = narrowed
	}
}

// refRoot is the variable a narrowing key starts from.
func refRoot(key string) string {
	root, _, _ := strings.Cut(key, ".")
	return root
}

// joinFlowPoints is the scope for code several points lead to: env, with each
// reference one of them holds a type for at the union of what it is at all of
// them.
func (c *Checker) joinFlowPoints(env *Environment, points []flowPoint) *Environment {
	if len(points) == 0 {
		return env
	}
	saved := c.env
	c.env = env
	defer func() { c.env = saved }()
	var joined *Environment
	done := map[string]bool{}
	for _, point := range points {
		for key := range point {
			if done[key] {
				continue
			}
			done[key] = true
			_, isConst, found := env.Resolve(refRoot(key))
			if !found && refRoot(key) != "this" {
				continue
			}
			before := c.currentTypeOfRef(key)
			var t types.Type
			for i, p := range points {
				at, ok := p[key]
				if !ok {
					at = before
				}
				if at == nil {
					t = nil
					break
				}
				if i == 0 {
					t = at
				} else {
					t = c.computeMergedType(t, at)
				}
			}
			if t == nil || before != nil && c.typesEqual(t, before) {
				continue
			}
			if joined == nil {
				joined = NewEnclosedEnvironment(env)
			}
			if strings.Contains(key, ".") {
				joined.narrowings[key] = t
			} else {
				joined.Define(key, t, isConst)
			}
		}
	}
	if joined == nil {
		return env
	}
	return joined
}

// currentTypeOfRef is the type a reference has in the current scope.
func (c *Checker) currentTypeOfRef(key string) types.Type {
	if !strings.Contains(key, ".") {
		if t, live := c.overlayFor(key); live {
			return t
		}
	}
	if t := typeOfRefIn(c.env, key); t != nil {
		return t
	}
	return c.declaredTypeOfRef(key)
}

// visitLoopBody checks the body of a for-of or for-in statement, whose end and
// every continue go back to its head.
func (c *Checker) visitLoopBody(body *parser.BlockStatement) {
	target, headEnv := c.loopTarget(), c.env
	c.loopDepth++
	c.visit(body)
	c.loopDepth--
	c.env = c.afterBody(target, headEnv)
	target.back = c.flowPointIn(target, false)
	c.env = headEnv
}

// afterBody is the scope in which what follows a loop body is checked, the
// update of a for statement or the condition of a do statement: head, with
// what the end of the body and every continue leave.
func (c *Checker) afterBody(t *jumpTarget, head *Environment) *Environment {
	points := t.continues
	if t.end != nil && c.endReachable(t.body) {
		points = append(points[:len(points):len(points)], t.end)
	}
	return c.joinFlowPoints(head, points)
}

// whereFalse is the current scope narrowed by cond being false, or nil when
// that says nothing.
func (c *Checker) whereFalse(cond parser.Expression) *Environment {
	var env *Environment
	if guard := c.detectTypeGuard(cond); guard != nil {
		env = c.applyInvertedTypeNarrowing(guard)
		env = c.completeMemberGuardElse(env, guard)
	}
	if env == nil {
		env = c.applyInvertedTruthinessNarrowing(cond)
	}
	return env
}

// leaveLoop gives the code after a loop, checked in the current scope, what
// the ways out of it leave: its condition being false, and every break.
func (c *Checker) leaveLoop(loop parser.Node, t *jumpTarget, cond parser.Expression) {
	if exit := t.exit; exit != nil {
		if !isTrueLiteral(cond) {
			c.env = c.joinFlowPoints(c.env, append(t.breaks, exit))
			return
		}
	}
	if len(t.breaks) == 0 {
		if cond != nil {
			if env := c.whereFalse(cond); env != nil {
				c.env = env
			}
		}
		return
	}
	points := t.breaks
	if f, isFor := loop.(*parser.ForStatement); !(isFor && isNilNode(f.Condition)) && !isTrueLiteral(cond) {
		exit := flowPoint{}
		if cond != nil {
			after := c.env
			if env := c.whereFalse(cond); env != nil {
				c.env = env
				exit = c.flowPointIn(&jumpTarget{base: after}, false)
				c.env = after
			}
		}
		points = append(points, exit)
	}
	c.env = c.joinFlowPoints(c.env, points)
}

// headSeeds are the types the loop variables a for statement declares with a
// union annotation have at its condition: what they are initialized with,
// joined with what the loop assigns, as for the variables of the code around
// a loop.
func (c *Checker) headSeeds(node *parser.ForStatement, check func()) map[string]types.Type {
	let, ok := node.Initializer.(*parser.LetStatement)
	if !ok || let == nil {
		return nil
	}
	entry := map[string]types.Type{}
	var keys []string
	for _, d := range let.Declarations {
		if d == nil || d.Name == nil || d.Value == nil || d.TypeAnnotation == nil {
			continue
		}
		initial := d.Value.GetComputedType()
		declared, _, _ := c.env.Resolve(d.Name.Value)
		if _, isUnion := declared.(*types.UnionType); !isUnion || initial == nil || initial == types.Any {
			continue
		}
		if reduced := c.assignmentReducedType(declared, c.assignedWidened(initial)); reduced != nil && !c.typesEqual(reduced, declared) {
			entry[d.Name.Value] = reduced
			keys = append(keys, d.Name.Value)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	saved := c.loopEntryTypes
	c.loopEntryTypes = entry
	rest := &parser.ForStatement{Token: node.Token, Condition: node.Condition, Update: node.Update, Body: node.Body}
	seeds := c.loopFixpointSeeds(rest, keys, c.env, c.loopTarget(), check)
	c.loopEntryTypes = saved
	return seeds
}
