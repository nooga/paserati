package compiler

import (
	"strings"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/vm"
)

// A compound assignment `x op= e` reads x before it evaluates e. When x lives
// in a register the operator can read that register directly, after e has run,
// which saves a move in every `s += i`. That is right only if nothing in e can
// change x. This file decides it.
//
// e changes x if it assigns x itself, or if it runs other code that can reach
// x: a closure that captured it, direct eval code, or a write to the mapped
// arguments object of a sloppy function whose parameter x is.

func isLogicalAssignment(op string) bool {
	return op == "&&=" || op == "||=" || op == "??="
}

// rhsMayChangeLocal reports whether evaluating rhs can change the variable
// name of this function, held in reg.
func (c *Compiler) rhsMayChangeLocal(name string, reg Register, rhs parser.Expression) bool {
	runsCode, assigns := c.operandEffects(name, rhs)
	if assigns {
		return true
	}
	if !runsCode {
		return false
	}
	if c.regAlloc.IsCaptured(reg) || c.seenDirectEval {
		return true
	}
	isParam := c.parameterNames[name] && !c.chunk.IsStrict
	if isParam && (c.seenArguments || mentionsIdentifier(rhs, "arguments")) {
		return true
	}
	// A closure made further down in a loop is there on the next iteration.
	later := c.loopCaptures()
	return later != nil && (later.eval || later.names[name] || isParam && later.arguments)
}

// operandEffects walks an operand. runsCode is whether evaluating it can run
// code outside of it (a call, a getter, a valueOf, a suspension); assigns is
// whether it contains, itself or in a function it creates, an assignment to
// name.
func (c *Compiler) operandEffects(name string, node parser.Node) (runsCode, assigns bool) {
	var walk func(n parser.Node)
	walk = func(n parser.Node) {
		if assigns || isNilASTNode(n) {
			return
		}
		switch x := n.(type) {
		case *parser.Identifier:
			runsCode = runsCode || c.mayBeGlobalAccessor(x)
			return
		case *parser.NumberLiteral, *parser.StringLiteral, *parser.BooleanLiteral,
			*parser.NullLiteral, *parser.UndefinedLiteral, *parser.BigIntLiteral,
			*parser.ThisExpression, *parser.RegexLiteral:
			return
		case *parser.FunctionLiteral, *parser.ArrowFunctionLiteral, *parser.ShorthandMethod,
			*parser.ClassExpression:
			// It is called, if at all, by something else in the operand.
			runsCode = true
			assigns = mentionsIdentifier(n, name)
			return
		case *parser.AssignmentExpression:
			if target, ok := parser.UnwrapTypeAssertions(x.Left).(*parser.Identifier); ok {
				if target.Value == name {
					assigns = true
					return
				}
			}
		case *parser.UpdateExpression:
			if target, ok := parser.UnwrapTypeAssertions(x.Argument).(*parser.Identifier); ok && target.Value == name {
				assigns = true
				return
			}
		case *parser.ArrayDestructuringAssignment, *parser.ObjectDestructuringAssignment:
			assigns = mentionsIdentifier(n, name)
		case *parser.CallExpression:
			if x.IsDirectEval {
				assigns = true
				return
			}
		case *parser.TernaryExpression, *parser.TypeofExpression, *parser.TypeAssertionExpression,
			*parser.SatisfiesExpression, *parser.NonNullExpression:
			// These run only what their operands run.
			walkChildren(n, walk)
			return
		case *parser.InfixExpression:
			switch x.Operator {
			case "&&", "||", "??", "===", "!==", ",":
				walkChildren(n, walk)
				return
			}
		case *parser.PrefixExpression:
			if x.Operator == "!" || x.Operator == "void" {
				walkChildren(n, walk)
				return
			}
		}
		runsCode = true
		walkChildren(n, walk)
	}
	walk(node)
	return runsCode, assigns
}

// mentionsIdentifier reports whether name occurs as an identifier anywhere in
// node, or node contains a direct eval, which may mention anything.
func mentionsIdentifier(node parser.Node, name string) bool {
	found := false
	var walk func(n parser.Node)
	walk = func(n parser.Node) {
		if found || isNilASTNode(n) {
			return
		}
		switch x := n.(type) {
		case *parser.Identifier:
			found = x.Value == name
			return
		case *parser.CallExpression:
			if x.IsDirectEval {
				found = true
				return
			}
		}
		walkChildren(n, walk)
	}
	walk(node)
	return found
}

// loopCaptureInfo is what the functions written inside a loop can reach.
type loopCaptureInfo struct {
	names     map[string]bool // identifiers that occur in them
	eval      bool            // the loop contains a direct eval
	arguments bool            // the loop mentions `arguments`
}

// enterLoop notes the outermost loop being compiled; the returned function
// undoes it.
func (c *Compiler) enterLoop(node parser.Node) func() {
	if c.outermostLoop != nil {
		return func() {}
	}
	c.outermostLoop = node
	return func() { c.outermostLoop, c.outermostLoopCaptures = nil, nil }
}

// loopCaptures scans the outermost loop around the code being compiled, once
// per loop; nil outside of loops.
func (c *Compiler) loopCaptures() *loopCaptureInfo {
	if c.outermostLoop == nil || c.outermostLoopCaptures != nil {
		return c.outermostLoopCaptures
	}
	info := &loopCaptureInfo{names: make(map[string]bool)}
	var walk func(n parser.Node, inFunction bool)
	walk = func(n parser.Node, inFunction bool) {
		if isNilASTNode(n) {
			return
		}
		switch x := n.(type) {
		case *parser.Identifier:
			if inFunction {
				info.names[x.Value] = true
			}
			if x.Value == "arguments" {
				info.arguments = true
			}
			return
		case *parser.CallExpression:
			if x.IsDirectEval {
				info.eval = true
			}
		case *parser.FunctionLiteral, *parser.ArrowFunctionLiteral, *parser.ShorthandMethod,
			*parser.ClassBody:
			inFunction = true
		}
		walkChildren(n, func(child parser.Node) { walk(child, inFunction) })
	}
	walk(c.outermostLoop, false)
	c.outermostLoopCaptures = info
	return info
}

// noteArguments records that this code uses the arguments object, which for
// an arrow function is that of the function around it.
func (c *Compiler) noteArguments() {
	for cc := c; cc != nil; cc = cc.enclosing {
		cc.seenArguments = true
		if !cc.isArrowFunction {
			return
		}
	}
}

// noteDirectEval records a direct eval in this function. It reaches the
// variables of every function around it.
func (c *Compiler) noteDirectEval() {
	for cc := c; cc != nil; cc = cc.enclosing {
		cc.seenDirectEval = true
	}
}

// compileImmutableAssignment compiles an assignment to a binding that cannot
// be assigned: a const, an import, a class's or strict function's own name.
// It throws a TypeError, but only when the store is reached: a compound
// operator reads the binding first, a logical one may not store at all, and
// the right side runs before the store.
func (c *Compiler) compileImmutableAssignment(node *parser.AssignmentExpression, target *parser.Identifier, mayBeUninitialized bool, hint Register) (Register, errors.PaseratiError) {
	line := node.Token.Line
	skipStore := -1
	rhsReg := hint
	if node.Operator != "=" {
		if _, err := c.compileNode(target, hint); err != nil {
			return BadRegister, err
		}
		rhsReg = c.regAlloc.Alloc()
		defer c.regAlloc.Free(rhsReg)
	}
	switch node.Operator {
	case "&&=":
		skipStore = c.emitPlaceholderJump(vm.OpJumpIfFalse, hint, line)
	case "||=":
		evalRHS := c.emitPlaceholderJump(vm.OpJumpIfFalse, hint, line)
		skipStore = c.emitPlaceholderJump(vm.OpJump, 0, line)
		c.patchJump(evalRHS)
	case "??=":
		c.emitIsNullish(rhsReg, hint, line)
		skipStore = c.emitPlaceholderJump(vm.OpJumpIfFalse, rhsReg, line)
	}
	if _, err := c.compileNode(node.Value, rhsReg); err != nil {
		return BadRegister, err
	}
	if node.Operator == "=" {
		if mayBeUninitialized {
			// Storing to it is a ReferenceError until its declaration runs.
			if _, err := c.compileNode(target, rhsReg); err != nil {
				return BadRegister, err
			}
		}
	} else if !isLogicalAssignment(node.Operator) {
		// The operator converts its operands, which may run code or throw.
		if !c.emitStandardBinaryOp(strings.TrimSuffix(node.Operator, "="), hint, hint, rhsReg, line) {
			return BadRegister, NewCompileError(node, "unsupported assignment operator '"+node.Operator+"'")
		}
	}
	c.emitConstAssignmentError(target.Value, line)
	if skipStore != -1 {
		c.patchJump(skipStore)
	}
	return hint, nil
}
