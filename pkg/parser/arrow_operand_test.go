package parser

import (
	"testing"

	"github.com/nooga/paserati/pkg/lexer"
)

// An arrow function is an AssignmentExpression, so it cannot be the operand
// of a unary or binary operator without parentheses (#793).
func TestArrowFunctionAsOperand(t *testing.T) {
	parses := func(src string) bool {
		_, errs := NewParser(lexer.NewLexer(src)).ParseProgram()
		return len(errs) == 0
	}
	for _, src := range []string{
		`await (async () => 0);`,
		`let f = () => 1;`,
		`f = async x => x;`,
		`f(() => 1, async () => 2, ...[() => 3]);`,
		`let g = a ? () => 1 : () => 2;`,
		`let h = a || (() => 1);`,
		`x => x, 1;`,
		`[() => 1, x => x];`,
		`let o = { a: () => 1, b: x => y => x };`,
		`function* gen() { yield () => 1; yield* (() => [])(); }`,
		`let as = (() => 1) as any;`,
		`let t = <T>(x: T) => x;`,
		`export default () => 1;`,
	} {
		if !parses(src) {
			t.Errorf("does not parse: %s", src)
		}
	}
	for _, src := range []string{
		`await async () => 0;`,
		`await () => 0;`,
		`await x => 0;`,
		`typeof () => 1;`,
		`!x => x;`,
		`1 + () => 1;`,
		`a || () => 1;`,
		`a ?? async () => 1;`,
	} {
		if parses(src) {
			t.Errorf("parses: %s", src)
		}
	}
}
