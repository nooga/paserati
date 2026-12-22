package checker

import (
	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/parser"
)

// visitComputedName visits the expression of a computed member name.
func (c *Checker) visitComputedName(expr parser.Expression) {
	saved := c.computedNameDepth
	c.computedNameDepth = c.functionNestingDepth + 1
	c.visit(expr)
	c.computedNameDepth = saved
}

func (c *Checker) reportSuperInComputedName(node parser.Node) {
	c.addErrorWithCode(node, errors.TS2466, "'super' cannot be referenced in a computed property name.")
}
