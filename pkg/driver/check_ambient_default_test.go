package driver

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// What an ambient module exports as default has its type for importers, and
// the name is declared for the whole module body.
func TestCheckAmbientModuleDefaultExports(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"lib.d.ts": `declare module "cls" { export const c: C; export default class C { x: number; again(): C } }
declare module "fn" { const g: typeof f; export default function f(a: string): number; }
declare module "val" { const v: { p: number }; export default v; }
declare module "iface" { export default interface I { q: string } }
`,
		"main.ts": `/// <reference path="./lib.d.ts" />
import C, { c } from "cls";
import f from "fn";
import v from "val";
import I from "iface";
new C().again().x.nope;
c.x.nope;
f("a").nope;
v.p.nope;
const i: I = { q: 1 };
new C().x.toFixed(); f("a"); v.p.toFixed();
`,
	}
	for name, src := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	paths := []string{filepath.Join(root, "lib.d.ts"), filepath.Join(root, "main.ts")}
	opts := DefaultCheckOptions()
	opts.SkipLibCheck = false
	var got []string
	for _, r := range NewPaserati().CheckFilesWithOptions(paths, opts) {
		for _, d := range r.Diagnostics {
			got = append(got, fmt.Sprintf("%s:%d %s", filepath.Base(r.Path), d.Pos().Line, d.Code()))
		}
	}
	want := []string{"main.ts:6 TS2339", "main.ts:7 TS2339", "main.ts:8 TS2339", "main.ts:9 TS2339", "main.ts:10 TS2322"}
	if !slices.Equal(got, want) {
		t.Errorf("diagnostics = %q, want %q", got, want)
	}
}
