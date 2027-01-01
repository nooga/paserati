package checker

import "github.com/nooga/paserati/pkg/parser"

// selfCalls tells the returns of a function being checked that only call that
// function: they say nothing about what it returns, so tsc leaves them out of
// the inferred return type (checkAndAggregateReturnExpressionTypes), and one
// with no other return returns never.
type selfCalls struct {
	name     string       // what the function is called in its body, "" for nothing
	env      *Environment // the scope of its body
	async    bool
	returned bool // a return statement called it
}

// enterSelfCalls starts the function called name whose body is checked in the
// current scope, and returns how to go back to the one around it. A function
// expression without a name goes by that of the constant it initializes.
func (c *Checker) enterSelfCalls(name string, params []*parser.Parameter, body parser.Node, async bool) func() {
	outer := c.selfCalls
	if name == "" || name == "<anonymous>" {
		name = c.constantFunctions()[body]
	}
	for _, p := range params {
		if p != nil && p.Name != nil && p.Name.Value == name {
			name = ""
		}
	}
	c.selfCalls = selfCalls{name: name, env: c.env, async: async}
	return func() { c.selfCalls = outer }
}

// isSelfCall reports whether value, returned by the function being checked, is
// a call of that function.
func (c *Checker) isSelfCall(value parser.Expression) bool {
	self := &c.selfCalls
	if self.name == "" {
		return false
	}
	if await, ok := value.(*parser.AwaitExpression); ok && self.async {
		value = await.Argument
	}
	call, ok := value.(*parser.CallExpression)
	if !ok {
		return false
	}
	callee, ok := call.Function.(*parser.Identifier)
	if !ok || callee.Value != self.name {
		return false
	}
	for env := c.env; env != nil && env != self.env; env = env.outer {
		if env.HasLocalSymbol(self.name) {
			return false
		}
	}
	return true
}

// constantFunctions are the names of the constants of the program that are
// function expressions, by the bodies of those.
func (c *Checker) constantFunctions() map[parser.Node]string {
	if c.program == nil || c.constFunctionsProgram == c.program {
		return c.constFunctions
	}
	c.constFunctionsProgram, c.constFunctions = c.program, map[parser.Node]string{}
	forEachDescendant(c.program, func(n parser.Node) {
		decl, ok := n.(*parser.ConstStatement)
		if !ok {
			return
		}
		for _, d := range decl.Declarations {
			if d == nil || d.Name == nil {
				continue
			}
			switch fn := d.Value.(type) {
			case *parser.ArrowFunctionLiteral:
				c.constFunctions[fn.Body] = d.Name.Value
			case *parser.FunctionLiteral:
				if fn.Body != nil {
					c.constFunctions[fn.Body] = d.Name.Value
				}
			}
		}
	})
	return c.constFunctions
}
