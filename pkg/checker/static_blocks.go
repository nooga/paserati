package checker

import (
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// checkStaticBlocks checks the `static { }` blocks of a class. Like a static
// method's body, a block sees the class object as `this` and the base class
// as `super`; unlike one it runs where the class is defined, so its uses of
// later declarations are not deferred. The caller sets up the class context.
func (c *Checker) checkStaticBlocks(className string, body *parser.ClassBody) {
	savedDepth := c.staticBlockDepth
	c.staticBlockDepth = c.functionNestingDepth + 1
	defer func() { c.staticBlockDepth = savedDepth }()
	// Its names resolve as in the scope the class is in: a missing one is not
	// left for a later pass to declare.
	c.strictDeferredMethodBodies = true
	for _, block := range body.StaticInitializers {
		if block == nil {
			continue
		}
		fn := &parser.FunctionLiteral{Token: block.Token, Body: block}
		c.noteImmediateFunction(fn)
		c.setClassContext(className, types.AccessContextStaticMethod)
		c.checkMethodBodyWithContext(fn)
	}
}

// inStaticBlock reports whether the innermost enclosing function is a class
// static block.
func (c *Checker) inStaticBlock() bool {
	return c.staticBlockDepth != 0 && c.functionNestingDepth == c.staticBlockDepth
}
