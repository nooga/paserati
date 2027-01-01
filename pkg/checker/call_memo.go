package checker

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// A call checks an argument several times: on its own, as each overload types
// it, and as the signature chosen does. The calls in that argument do the
// same, so nested calls would take time exponential in their depth. callMemo
// remembers what checking a call inside the arguments of another gave, for
// each type it was expected to have and the types of what it names (a context
// may give the parameters of a function around it others). tsc's
// resolvedSignature keeps the first result for good.
//
// It lives as long as the check of the outermost call. What is checked once is
// not remembered.
type callMemo struct {
	visited map[parser.Node]bool
	calls   map[parser.Node]*memoizedCall
}

// memoizedCall is a call checked more than once.
type memoizedCall struct {
	nodes   []typedNode // the call and all in it
	refs    []string    // the variables and references to members in it
	changes bool        // it assigns, so checking it does more than type it
	results []*callResult
}

type typedNode interface {
	GetComputedType() types.Type
	SetComputedType(types.Type)
}

// callResult is what a visit of a call did.
type callResult struct {
	expected    types.Type
	contextKey  string // what identifies expected, if anything but itself
	speculative bool
	retries     int
	this        types.Type
	names       []types.Type // what the refs of the call were

	types              []types.Type // of its nodes
	errors             []errors.PaseratiError
	reported, relation map[string]bool
	reports            int
}

// sameVisit reports whether r was of a visit like o.
func (r *callResult) sameVisit(o *callResult) bool {
	return (r.expected == o.expected || r.contextKey != "" && r.contextKey == o.contextKey) &&
		r.speculative == o.speculative && r.retries == o.retries && r.this == o.this &&
		slices.EqualFunc(r.names, o.names, func(a, b types.Type) bool {
			return a == b || a != nil && b != nil && a.Equals(b)
		})
}

// memoizeCall runs check, the check of the call node as an expected, or takes
// over what it did before.
func (c *Checker) memoizeCall(node parser.Node, expected types.Type, check func()) {
	memo := c.callMemo
	if memo == nil {
		c.callMemo = &callMemo{visited: map[parser.Node]bool{}, calls: map[parser.Node]*memoizedCall{}}
		check()
		c.callMemo = nil
		return
	}
	if !memo.visited[node] {
		memo.visited[node] = true
		check()
		return
	}
	call := memo.calls[node]
	if call == nil {
		call = newMemoizedCall(node)
		memo.calls[node] = call
	}
	if call.changes {
		check()
		return
	}

	r := &callResult{expected: expected, speculative: c.speculating > 0, retries: c.contextRetries, this: c.currentThisType}
	if expected != nil {
		r.contextKey, _ = c.rel.TypeKey(expected)
	}
	for _, ref := range call.refs {
		r.names = append(r.names, typeOfRefIn(c.env, ref), c.flowNarrowOverlay[ref])
		if !strings.Contains(ref, ".") {
			r.names = append(r.names, c.env.ResolveDeclaredType(ref))
			if tp, ok := c.env.ResolveTypeParameter(ref); ok {
				r.names = append(r.names, &types.TypeParameterType{Parameter: tp})
			}
		}
	}
	for _, done := range call.results {
		if done.sameVisit(r) {
			for i, n := range call.nodes {
				n.SetComputedType(done.types[i])
			}
			c.reportAgain(done)
			return
		}
	}

	outerErrors, outerReported, outerRelation, outerReports := c.errors, c.reportedErrors, c.reportedRelationDiagnostics, c.reports
	c.errors, c.reportedErrors, c.reportedRelationDiagnostics = nil, nil, nil
	check()
	r.errors, r.reported, r.relation, r.reports = c.errors, c.reportedErrors, c.reportedRelationDiagnostics, c.reports-outerReports
	c.errors, c.reportedErrors, c.reportedRelationDiagnostics, c.reports = outerErrors, outerReported, outerRelation, outerReports
	c.reportAgain(r)
	r.types = make([]types.Type, len(call.nodes))
	for i, n := range call.nodes {
		r.types[i] = n.GetComputedType()
	}
	call.results = append(call.results, r)
}

// newMemoizedCall looks up what the check of the call node depends on.
func newMemoizedCall(node parser.Node) *memoizedCall {
	call := &memoizedCall{}
	refs := map[string]bool{}
	names := map[parser.Node]bool{} // of members: not variables
	forEachNode(node, func(n parser.Node) bool {
		if typed, ok := n.(typedNode); ok {
			call.nodes = append(call.nodes, typed)
		}
		switch n := n.(type) {
		case *parser.Identifier:
			if !names[n] {
				refs[n.Value] = true
			}
		case *parser.MemberExpression:
			names[n.Property] = true
			if key := expressionToNarrowingKey(n); key != "" {
				refs[key] = true
			}
		case *parser.IndexExpression:
			if key := expressionToNarrowingKey(n); key != "" {
				refs[key] = true
			}
		case *parser.OptionalChainingExpression:
			names[n.Property] = true
			if key := expressionToNarrowingKey(n); key != "" {
				refs[key] = true
			}
		case *parser.ObjectLiteral:
			for _, p := range n.Properties {
				if p != nil {
					names[p.Key] = true
				}
			}
		}
		return true
	})
	forEachEagerNode(node, func(n parser.Node) bool {
		switch n.(type) {
		case *parser.AssignmentExpression, *parser.UpdateExpression:
			call.changes = true
		}
		return !call.changes
	})
	call.refs = slices.Sorted(maps.Keys(refs))
	return call
}

// reportAgain reports the diagnostics of r that have not been.
func (c *Checker) reportAgain(r *callResult) {
	c.reports += r.reports
	for _, e := range r.errors {
		if te, ok := e.(*errors.TypeError); ok {
			key := fmt.Sprintf("%d:%s:%s", te.Position.StartPos, te.ErrorCode, te.Msg)
			coded, relation := r.reported[key], r.relation[key]
			if coded && c.reportedErrors[key] || relation && c.reportedRelationDiagnostics[key] {
				continue
			}
			if coded {
				if c.reportedErrors == nil {
					c.reportedErrors = map[string]bool{}
				}
				c.reportedErrors[key] = true
			}
			if relation {
				if c.reportedRelationDiagnostics == nil {
					c.reportedRelationDiagnostics = map[string]bool{}
				}
				c.reportedRelationDiagnostics[key] = true
			}
		}
		c.errors = append(c.errors, e)
	}
}

// outsideCalls suspends the memory of calls while a declaration elsewhere is
// checked; the result ends that.
func (c *Checker) outsideCalls() func() {
	memo := c.callMemo
	c.callMemo = nil
	return func() { c.callMemo = memo }
}
