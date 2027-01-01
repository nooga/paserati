package driver

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// TestCheckNestedCalls checks calls nested deep in the arguments of others.
// Each argument of an overloaded call is checked more than once, so the time
// this takes is exponential in the depth unless what the calls inside gave is
// remembered.
func TestCheckNestedCalls(t *testing.T) {
	const depth = 20
	nests := map[string]string{
		"new Map":     `new Map([["k", @]])`,
		"values":      `Array.from(Object.values({ a: @ }))`,
		"fromEntries": `Object.fromEntries([["e", @]])`,
		"Promise.all": `Promise.all([@, Promise.resolve(1)])`,
		"mixed":       `new Map([["m", Array.from(Object.values({ a: Object.fromEntries([["e", new Set([@])]]) }))]])`,
		"callback":    `Object.fromEntries(Object.entries({ a: 1 }).map(([k#, v#]) => [k#, @] as const))`,
		"block body":  `Array.from([1, 2], (x#) => { const y# = x# + 1; for (let i = 0; i < y#; i++) { String(i); } return @; })`,
		"then":        `Promise.resolve(1).then((n#) => @)`,
		"reduce":      `[1, 2].reduce((a#, b#) => a# + b# + [@].length, 0)`,
		"declared":    `pick("a", @)`,
	}
	for name, nest := range nests {
		t.Run(name, func(t *testing.T) {
			limit := time.AfterFunc(30*time.Second, func() { panic("checking nested calls takes too long: " + name) })
			defer limit.Stop()
			expr := "(1).nope"
			for i := range depth {
				expr = strings.Replace(strings.ReplaceAll(nest, "#", fmt.Sprint(i)), "@", expr, 1)
			}
			src := "declare function pick<T>(k: string, v: T): T[];\ndeclare function pick<T>(k: number, v: T): Set<T>;\n" +
				"export const out = " + expr + ";\nexport const wrong: null = out;\n"
			got := checkSource(t, src, DefaultCheckOptions())
			// The error at the bottom, once, and the type of the whole.
			if want := "3 TS2339, 4 TS2322"; got != want {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}
}

// TestCheckRepeatedCalls checks calls that mean something else each time they
// are checked.
func TestCheckRepeatedCalls(t *testing.T) {
	src := `declare function each<T>(xs: string, f: (x: string) => T): T;
declare function each<T>(xs: number[], f: (x: number) => T): T;
declare function box<T>(v: T): { box: T };
export const a = each([1], x => box(box(x)));
export const a1: { box: { box: number } } = a;
export const a2: { box: { box: string } } = a;
export const b = each([1], x => box(box(x.length)));
export const c = each([1], x => { let y: number | string = x; const r = box(box(y)); y = "s"; return [r, box(box(y))] as const; });
export const c1: { box: { box: number } } = c[0];
export const c2: { box: { box: string } } = c[1];
export const c3: { box: { box: number } } = c[1];
export const d = each([1], x => {
  let last: number | undefined;
  for (let i = 0; i < x; i++) { const seen = box(box(last)); const s: { box: { box: undefined } } = seen; last = i; }
  return last;
});
let n: number | string = "a";
export const e = each([1], x => box(box(n = x)));
export const e0 = each([1], box(() => box(n = 1)).box);
const o: { p: number | string } = { p: 1 };
export const f = each([1], x => { if (typeof o.p === "string") return box(box(o.p)); return box(box("")); });
export const f1: { box: { box: string } } = f;
`
	want := "6 TS2322, 7 TS2339, 11 TS2322, 14 TS2322"
	if got := checkSource(t, src, DefaultCheckOptions()); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// TestCheckBuiltinResultMembers checks members of what the typed built-ins
// give, after the same call narrowed by !.
func TestCheckBuiltinResultMembers(t *testing.T) {
	src := `const us = [{ id: 1, n: "a" }];
const m = new Map(us.map(u => [u.id, u] as const));
m.get(1)!.nope;
m.get(1).id;
new Response("x").status.trim();
export {};
`
	want := "3 TS2339, 4 TS2532, 5 TS2339"
	if got := checkSource(t, src, DefaultCheckOptions()); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
