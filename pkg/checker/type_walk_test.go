package checker

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nooga/paserati/pkg/lexer"
	"github.com/nooga/paserati/pkg/parser"
)

// schemaProgram declares a schema library shaped like zod (interfaces with
// many methods, shapes mapped with an as clause) and uses it n times.
func schemaProgram(n int) string {
	var b strings.Builder
	b.WriteString("interface Schema<O> { _zod: { output: O; optout?: \"optional\" };\n")
	for i := range 40 {
		fmt.Fprintf(&b, "  m%d(check: (value: O) => boolean, message?: { text: string }): this;\n", i)
	}
	b.WriteString(`  array(): Arr<this>;
}
interface Str extends Schema<string> { min(n: number): Str; email(): Str; optional(): Opt<Str>; date(): Dat }
interface Num extends Schema<number> { min(n: number): Num; int(): Num; optional(): Opt<Num>; str(): Str }
interface Dat extends Schema<Date> { min(d: Date): Dat; num(): Num; str(): Str }
interface Arr<T extends Schema<any>> extends Schema<T["_zod"]["output"][]> { element: T }
interface Opt<T extends Schema<any>> extends Schema<T["_zod"]["output"] | undefined> {
  _zod: { output: T["_zod"]["output"] | undefined; optout: "optional" };
  unwrap(): T;
}
type Shape = { [k: string]: Schema<any> };
type IsOpt = { _zod: { optout: "optional" } };
type Out<S extends Shape> = { [k in keyof S as S[k] extends IsOpt ? never : k]: S[k]["_zod"]["output"] }
  & { [k in keyof S as S[k] extends IsOpt ? k : never]?: S[k]["_zod"]["output"] };
interface Obj<S extends Shape> extends Schema<Out<S>> {
  shape: S;
  parse(x: unknown): Out<S>;
  partial(): Obj<{ [k in keyof S]: Opt<S[k]> }>;
}
declare function str(): Str;
declare function num(): Num;
declare function dat(): Dat;
declare function object<S extends Shape>(shape: S): Obj<S>;
`)
	for i := range n {
		fmt.Fprintf(&b, "const S%d = object({ id%d: str(), a: num().optional(), b: str().array(), c: dat() });\n", i, i)
		fmt.Fprintf(&b, "const v%d: string = S%d.parse(0).id%d;\n", i, i, i)
		fmt.Fprintf(&b, "const p%d: Date | undefined = S%d.partial().parse(0).c;\n", i, i)
	}
	return b.String()
}

// What a schema costs to check must not include walking the library's
// declarations again: with zod, asking of every member of every shape
// whether it mentions the mapped type's key took 0.3 s a schema.
func TestTypeWalksPerSchema(t *testing.T) {
	visits := func(n int) int64 {
		prog, perrs := parser.NewParser(lexer.NewLexer(schemaProgram(n))).ParseProgram()
		if len(perrs) > 0 {
			t.Fatalf("parse: %v", perrs)
		}
		before := typeWalkVisits.Load()
		if errs := NewChecker().Check(prog); len(errs) > 0 {
			t.Fatalf("%d schemas: %v", n, errs[0])
		}
		return typeWalkVisits.Load() - before
	}
	few, many := visits(5), visits(25)
	perSchema := (many - few) / 20
	t.Logf("%d visits for 5 schemas, %d for 25: %d a schema", few, many, perSchema)
	if perSchema > maxVisitsPerSchema {
		t.Errorf("a schema costs %d object visits looking for type parameters, want at most %d", perSchema, maxVisitsPerSchema)
	}
}

const maxVisitsPerSchema = 20000
