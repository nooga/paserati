package checker

import (
	"fmt"
	"strings"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/lexer"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// reportOverloadFailure reports why no overload accepted a call, following the
// way TypeScript's resolveCall chooses its diagnostic:
//   - no overload has a matching argument count: TS2575 when the count falls
//     between what overloads accept, otherwise TS2554
//   - exactly one overload has a matching count: TS2345 on its first bad argument
//   - several do: TS2769, located on the argument all of them reject, or on the
//     call when they disagree.
//
// argTypesFor gives the argument types as an overload was tried with.
func (c *Checker) reportOverloadFailure(node *parser.CallExpression, argTypesFor func(*types.Signature) []types.Type, sigs []*types.Signature) {
	n := len(argTypesFor(sigs[0]))
	noOverloadMessage := "No overload matches this call." + c.overloadFailureDetails(node, argTypesFor, sigs)
	if c.reportSpreadArity(node.Arguments, sigs...) {
		return
	}

	var withArity []*types.Signature
	for _, sig := range sigs {
		if acceptsArgumentCount(sig, node.Arguments) {
			withArity = append(withArity, sig)
		}
	}

	if len(withArity) == 0 {
		c.reportOverloadArityError(node, node.Arguments, n, sigs)
		return
	}

	// report reports what keeps the arguments from sig, as if it were the
	// only signature.
	report := func(sig *types.Signature) {
		argTypes := argTypesFor(sig)
		if i := c.firstArgumentMismatch(node, sig, argTypes); i >= 0 && i < len(node.Arguments) {
			c.reportNotAssignable(node.Arguments[i], node.Arguments[i], argTypes[i], parameterTypeAt(sig, i), headArgument)
		}
	}

	if len(withArity) == 1 {
		before := len(c.errors)
		report(withArity[0])
		if len(c.errors) == before {
			c.addErrorAtCallee(node, errors.TS2769, noOverloadMessage)
		}
		return
	}

	// With more than three candidates tsc explains only the last. Otherwise
	// the error is where all of them fail, if that is one place.
	candidates := withArity
	if len(candidates) > 3 {
		candidates = candidates[len(candidates)-1:]
	}
	var places []errors.Position
	var fewest []errors.Position
	several := false
	for _, sig := range candidates {
		found := c.errorPlaces(func() { report(sig) })
		if len(found) == 0 {
			places = nil
			break
		}
		several = several || len(found) > 1
		if fewest == nil || len(found) < len(fewest) {
			fewest = found
		}
		places = append(places, found...)
	}
	if several && places != nil {
		places = fewest
	}
	if len(withArity) > 3 && len(places) > 0 {
		for _, at := range places {
			c.addErrorAtPosition(at, errors.TS2769, noOverloadMessage)
		}
		return
	}
	for _, at := range places {
		if at.StartPos != places[0].StartPos || at.EndPos != places[0].EndPos {
			places = nil
			break
		}
	}
	if len(places) > 0 {
		c.addErrorAtPosition(places[0], errors.TS2769, noOverloadMessage)
		return
	}
	c.addErrorAtCallee(node, errors.TS2769, noOverloadMessage)
}

// errorPlaces is where the diagnostics are that fn reports; they are
// discarded.
func (c *Checker) errorPlaces(fn func()) []errors.Position {
	var places []errors.Position
	c.speculate(func() {
		n := len(c.errors)
		fn()
		for _, e := range c.errors[n:] {
			if te, ok := e.(*errors.TypeError); ok {
				places = append(places, te.Position)
			}
		}
	})
	return places
}

// addErrorAtCallee reports an error about a call as a whole where tsc does
// (getDiagnosticSpanForCallNode): on the name of the method called, or the
// start of any other callee. That of `new C()` is pointed at when no overload fits,
// but not for the number of arguments.
func (c *Checker) addErrorAtCallee(node parser.Node, code, message string) {
	call, ok := node.(*parser.CallExpression)
	if !ok || call.Function == nil || code != errors.TS2769 && call.Token != nil && call.Token.Type == lexer.NEW {
		c.addErrorWithCode(node, code, message)
		return
	}
	var name parser.Expression
	switch fn := call.Function.(type) {
	case *parser.MemberExpression:
		name = fn.Property
	case *parser.OptionalChainingExpression:
		name = fn.Property
	}
	if name == nil {
		name = call.Function
	}
	c.addErrorAtStart(name, code, message)
}

// reportArity reports a call or `new` with actual arguments where between min
// and max are expected: the first one too many, or the callee.
func (c *Checker) reportArity(node parser.Node, args []parser.Expression, min, max, actual int) {
	message := formatArityError(min, max, actual)
	if actual > max && max < len(args) {
		c.addErrorAtStart(args[max], errors.TS2554, message)
		return
	}
	if min == 1 && max == 1 && actual == 0 && c.missingVoid(node) {
		c.addErrorAtCallee(node, errors.TS2794, "Expected 1 arguments, but got 0. Did you forget to include 'void' in your type argument to 'Promise'?")
		return
	}
	c.addErrorAtCallee(node, errors.TS2554, message)
}

// reportOverloadArityError mirrors TypeScript's getArgumentArityError for a set
// of overloads none of which accepts n arguments.
func (c *Checker) reportOverloadArityError(node parser.Node, args []parser.Expression, n int, sigs []*types.Signature) {
	min, max := -1, -1
	hasRest := false
	for _, sig := range sigs {
		required, count := requiredParameterCount(sig), len(sig.ParameterTypes)
		if min == -1 || required < min {
			min = required
		}
		if count > max {
			max = count
		}
		if sig.IsVariadic {
			hasRest = true
		}
	}
	if min < n && n < max {
		below, above := -1, -1
		for _, sig := range sigs {
			count := len(sig.ParameterTypes)
			if count < n && count > below {
				below = count
			}
			if count > n && (above == -1 || count < above) {
				above = count
			}
		}
		c.addErrorAtCallee(node, errors.TS2575, fmt.Sprintf(
			"No overload expects %d arguments, but overloads do exist that expect either %d or %d arguments.", n, below, above))
		return
	}
	expected := fmt.Sprintf("%d", min)
	if !hasRest && min < max {
		expected = fmt.Sprintf("%d-%d", min, max)
	}
	message := fmt.Sprintf("Expected %s arguments, but got %d.", expected, n)
	if hasRest {
		message = fmt.Sprintf("Expected at least %s arguments, but got %d.", expected, n)
		c.addErrorAtCallee(node, errors.TS2555, message)
		return
	}
	if n > max && max < len(args) {
		c.addErrorWithCode(args[max], errors.TS2554, message)
		return
	}
	c.addErrorAtCallee(node, errors.TS2554, message)
}

func (c *Checker) firstArgumentMismatch(node *parser.CallExpression, sig *types.Signature, argTypes []types.Type) int {
	for i, argType := range argTypes {
		paramType := parameterTypeAt(sig, i)
		if paramType != nil && !c.overloadArgMatches(node, i, argType, paramType) {
			return i
		}
	}
	return -1
}

// overloadFailureDetails lists, tsc-style, why each overload rejected the
// call: its signature followed by the first error it gave. Overloads whose
// failure cannot be pinned on an argument (generic signatures are not
// inferred here) are left out.
func (c *Checker) overloadFailureDetails(node *parser.CallExpression, argTypesFor func(*types.Signature) []types.Type, sigs []*types.Signature) string {
	n := len(argTypesFor(sigs[0]))
	detail := func(sig *types.Signature) string {
		argTypes := argTypesFor(sig)
		if n < requiredParameterCount(sig) || (!sig.IsVariadic && sig.RestParameterType == nil && n > len(sig.ParameterTypes)) {
			required, count := requiredParameterCount(sig), len(sig.ParameterTypes)
			expected := fmt.Sprintf("%d", required)
			if sig.RestParameterType == nil && !sig.IsVariadic && required < count {
				expected = fmt.Sprintf("%d-%d", required, count)
			}
			if sig.RestParameterType != nil || sig.IsVariadic {
				return fmt.Sprintf("Expected at least %s arguments, but got %d.", expected, n)
			}
			return fmt.Sprintf("Expected %s arguments, but got %d.", expected, n)
		}
		i := c.firstArgumentMismatch(node, sig, argTypes)
		// A fresh object literal with a property the parameter lacks fails
		// on that property, even when it also misses required ones.
		for k := 0; k < n && k < len(node.Arguments) && k < len(sig.ParameterTypes) && (i < 0 || k <= i); k++ {
			if _, isLit := node.Arguments[k].(*parser.ObjectLiteral); !isLit || sig.ParameterTypes[k] == nil || c.typeContainsTypeParameter(sig.ParameterTypes[k]) {
				continue
			}
			if ex := c.findExcessProperty(node.Arguments[k], sig.ParameterTypes[k]); ex != nil {
				_, tgtStr := c.getAssignmentErrorTypes(argTypes[k], sig.ParameterTypes[k])
				return fmt.Sprintf("Object literal may only specify known properties, but '%s' does not exist in type '%s'.", ex.name, tgtStr)
			}
		}
		if i < 0 || i >= len(sig.ParameterTypes) {
			return ""
		}
		return c.argumentNotAssignableMessage(argTypes[i], sig.ParameterTypes[i])
	}

	var out strings.Builder
	if len(sigs) > 3 {
		last := sigs[len(sigs)-1]
		if msg := detail(last); msg != "" {
			out.WriteString("\n  The last overload gave the following error.\n    " + msg)
		}
		return out.String()
	}
	for i, sig := range sigs {
		msg := detail(sig)
		if msg == "" {
			continue
		}
		fmt.Fprintf(&out, "\n  Overload %d of %d, '%s', gave the following error.\n    %s", i+1, len(sigs), overloadSignatureText(sig), msg)
	}
	return out.String()
}

// overloadSignatureText prints a signature the way tsc quotes it in
// diagnostics: `(name: T, other?: U): R`.
func overloadSignatureText(sig *types.Signature) string {
	var b strings.Builder
	b.WriteString("(")
	for i, p := range sig.ParameterTypes {
		if i > 0 {
			b.WriteString(", ")
		}
		name := fmt.Sprintf("arg%d", i)
		if i < len(sig.ParameterNames) && sig.ParameterNames[i] != "" {
			name = sig.ParameterNames[i]
		}
		if sig.IsVariadic && i == len(sig.ParameterTypes)-1 {
			b.WriteString("...")
		}
		b.WriteString(name)
		if i < len(sig.OptionalParams) && sig.OptionalParams[i] {
			b.WriteString("?")
		}
		b.WriteString(": ")
		if p != nil {
			b.WriteString(p.String())
		} else {
			b.WriteString("any")
		}
	}
	if sig.RestParameterType != nil {
		if len(sig.ParameterTypes) > 0 {
			b.WriteString(", ")
		}
		b.WriteString("...rest: " + sig.RestParameterType.String())
	}
	b.WriteString("): ")
	if sig.ReturnType != nil {
		b.WriteString(sig.ReturnType.String())
	} else {
		b.WriteString("void")
	}
	return b.String()
}

// checkOverloadedConstructArity reports a `new` whose argument count no
// construct signature accepts. FIXME: argument types are not checked
// against a built-in's overloaded construct signatures (a class's are, in
// newThroughConstructSignatures).
func (c *Checker) checkOverloadedConstructArity(node *parser.NewExpression, sigs []*types.Signature) {
	for _, sig := range sigs {
		if acceptsArgumentCount(sig, node.Arguments) {
			return
		}
	}
	if !c.reportSpreadArity(node.Arguments, sigs...) {
		c.reportOverloadArityError(node, node.Arguments, len(node.Arguments), sigs)
	}
}
