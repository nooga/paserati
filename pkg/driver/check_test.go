package driver

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/nooga/paserati/pkg/nodemodules"
)

func TestCheckFiles(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		// A typed package: its types reach the checker, its body never runs.
		"node_modules/pkg/package.json": `{"exports":{".":{"types":"./index.d.ts","import":"./index.js"}}}`,
		"node_modules/pkg/index.d.ts":   "export declare function twice(n: number): number;\nexport declare const broken: Missing;\n",
		"node_modules/pkg/index.js":     "throw new Error('must not run');\n",
		"lib.ts":                        "export const base: number = 1;\n",
		"main.ts":                       "import { twice } from \"pkg\";\nimport { base } from \"./lib.ts\";\nconst s: string = twice(base);\n",
	}
	for p, content := range files {
		full := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}

	p := NewPaserati()
	p.AddResolver(nodemodules.NewResolver(nodemodules.Options{Mode: nodemodules.Types}))
	results := p.CheckFiles([]string{"main.ts"})

	byFile := map[string][]string{}
	for _, r := range results {
		if r.LoadError != nil {
			t.Fatalf("%s: load error: %v", r.Path, r.LoadError)
		}
		rel, _ := filepath.Rel(root, r.Path)
		for _, d := range r.Diagnostics {
			byFile[rel] = append(byFile[rel], d.Code()+" "+d.Message())
		}
		if _, ok := byFile[rel]; !ok {
			byFile[rel] = nil
		}
	}
	if _, ok := byFile["lib.ts"]; !ok {
		t.Errorf("lib.ts (imported) was not checked: %v", byFile)
	}
	for f := range byFile {
		if strings.Contains(f, "node_modules") {
			t.Errorf("library file %s reported (skipLibCheck)", f)
		}
	}
	got := byFile["main.ts"]
	if len(got) != 1 || !strings.Contains(got[0], "TS2322") || !strings.Contains(got[0], "'number' is not assignable to type 'string'") {
		t.Errorf("main.ts diagnostics = %q, want one TS2322 number-to-string", got)
	}
}

func TestCheckFilesReportsSyntaxErrors(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bad.ts"), []byte("const x = ;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	results := NewPaserati().CheckFiles([]string{"bad.ts"})
	var got []string
	for _, r := range results {
		for _, d := range r.Diagnostics {
			got = append(got, d.Code())
		}
	}
	if len(got) != 1 || got[0] != "TS1109" {
		t.Errorf("diagnostics = %v, want [TS1109]", got)
	}
}

// TestCheckFilesGlobalDeclarations checks @types/node's web-globals pattern:
// a module-local interface feeds a `declare global` interface through a
// `typeof globalThis` conditional, and a global extended by one file
// (EventTarget) is declared by a file loaded after it.
func TestCheckFilesGlobalDeclarations(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"node_modules/@types/web/package.json": `{"types":"index.d.ts"}`,
		"node_modules/@types/web/index.d.ts":   "/// <reference path=\"abort.d.ts\" />\n/// <reference path=\"events.d.ts\" />\n",
		"node_modules/@types/web/abort.d.ts": "export {};\n" +
			"type _AbortSignal = typeof globalThis extends { onmessage: any } ? {} : AbortSignal;\n" +
			"interface AbortSignal extends EventTarget { readonly aborted: boolean; }\n" +
			"declare global { interface AbortSignal extends _AbortSignal {} }\n",
		"node_modules/@types/web/events.d.ts": "export {};\n" +
			"type _EventTarget = typeof globalThis extends { onmessage: any } ? {} : EventTarget;\n" +
			"interface EventTarget { addEventListener(type: string, listener: () => void): void; }\n" +
			"declare global { interface EventTarget extends _EventTarget {} }\n",
		"main.ts": "declare const s: AbortSignal;\n" +
			"s.addEventListener(\"abort\", () => {});\n" +
			"const a: boolean = s.aborted;\n" +
			"const bad: number = s.aborted;\n" +
			"export {};\n",
	}
	for p, content := range files {
		full := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}

	p := NewPaserati()
	p.AddResolver(nodemodules.NewResolver(nodemodules.Options{Mode: nodemodules.Types}))
	opts := DefaultCheckOptions()
	opts.Types = []string{"web"}
	opts.TypesFrom = root
	var got []string
	for _, r := range p.CheckFilesWithOptions([]string{"main.ts"}, opts) {
		for _, d := range r.Diagnostics {
			got = append(got, d.Code()+" "+d.Message())
		}
	}
	want := "TS2322 Type 'boolean' is not assignable to type 'number'."
	if len(got) != 1 || got[0] != want {
		t.Errorf("diagnostics = %q, want only %q", got, want)
	}
}

// A global declared by a module loaded late (vitest's index.d.ts imports
// 'chai' after the chunk that maps over Chai.Assertion) is visible to the
// modules checked before it: tsc binds every file's globals first.
func TestCheckFilesGlobalDeclaredLater(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"lib.d.ts": "type VA<A> = { [K in keyof A]: A[K] extends Chai.Assertion ? Asrt : A[K] };\n" +
			"export interface Asrt extends VA<Chai.Assertion> { toBe(v: any): void; }\n" +
			"export declare function expect(v: any): Asrt;\n",
		"chai.d.ts": "declare global { namespace Chai { interface Assertion { not: Assertion; } } }\nexport {};\n",
		"idx.d.ts":  "export * from './lib';\nimport './chai';\n",
		"main.ts":   "import { expect } from './idx';\nexpect(1).not.toBe(2);\nconst bad: number = expect(1).not;\nexport {};\n",
	}
	for p, content := range files {
		full := filepath.Join(root, filepath.FromSlash(p))
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}

	p := NewPaserati()
	var got []string
	for _, r := range p.CheckFilesWithOptions([]string{"main.ts"}, DefaultCheckOptions()) {
		if r.LoadError != nil {
			t.Fatalf("%s: load error: %v", r.Path, r.LoadError)
		}
		for _, d := range r.Diagnostics {
			got = append(got, d.Code()+" "+d.Message())
		}
	}
	want := "TS2322 Type 'Asrt' is not assignable to type 'number'."
	if len(got) != 1 || got[0] != want {
		t.Errorf("diagnostics = %q, want only %q", got, want)
	}
}

// `(typeof xs)[number]` names xs where it was written: an alias of it (and
// a member typed by the alias) means the same in a module importing it,
// where xs is not in scope.
func TestCheckFilesTypeofAliasAcrossModules(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"a.ts": "export const procedureTypes = ['query', 'mutation'] as const;\n" +
			"export type ProcedureType = (typeof procedureTypes)[number];\n" +
			"export interface X { t: ProcedureType }\n",
		"main.ts": "import type { ProcedureType, X } from './a';\n" +
			"const p: ProcedureType = 'query';\nconst x: X = { t: 'mutation' };\nconst bad: ProcedureType = 'nope';\nexport {};\n",
	}
	for p, content := range files {
		if err := os.WriteFile(filepath.Join(root, p), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}

	p := NewPaserati()
	var got []string
	for _, r := range p.CheckFilesWithOptions([]string{"main.ts"}, DefaultCheckOptions()) {
		if r.LoadError != nil {
			t.Fatalf("%s: load error: %v", r.Path, r.LoadError)
		}
		for _, d := range r.Diagnostics {
			got = append(got, d.Code()+" "+d.Message())
		}
	}
	want := "TS2322 Type '\"nope\"' is not assignable to type '\"query\" | \"mutation\"'."
	if len(got) != 1 || got[0] != want {
		t.Errorf("diagnostics = %q, want only %q", got, want)
	}
}

// A module's imports are its own: a module checked after it does not see
// them as globals.
func TestCheckFilesImportsDoNotLeakAsGlobals(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"b.ts":    "export const procedureTypes = ['query'] as const;\n",
		"a.ts":    "import { procedureTypes } from './b';\nexport const n = procedureTypes.length;\n",
		"main.ts": "import { n } from './a';\nexport type P = (typeof procedureTypes)[number];\nexport const m = n;\n",
	}
	for p, content := range files {
		if err := os.WriteFile(filepath.Join(root, p), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}

	p := NewPaserati()
	var got []string
	for _, r := range p.CheckFilesWithOptions([]string{"main.ts"}, DefaultCheckOptions()) {
		if r.LoadError != nil {
			t.Fatalf("%s: load error: %v", r.Path, r.LoadError)
		}
		for _, d := range r.Diagnostics {
			got = append(got, d.Code()+" "+d.Message())
		}
	}
	want := "TS2304 Cannot find name 'procedureTypes'."
	if len(got) != 1 || got[0] != want {
		t.Errorf("diagnostics = %q, want only %q", got, want)
	}
}

// A module augmentation merges into the module it names, as vitest adds its
// snapshot matchers to Assertion: from a chunk the augmented module itself
// imports (so the target is still being checked), through a re-export, and
// into instances made while the interface was declared (`rejects`).
func TestCheckFilesModuleAugmentation(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"node_modules/testlib/package.json": `{"types":"index.d.ts"}`,
		"node_modules/testlib/index.d.ts": "export { Assertion, expect } from './core.js';\n" +
			"import './snapshot.js';\n",
		"node_modules/testlib/core.d.ts": "type PromisifyAssertion<T> = Assertion<Promise<void>, Awaited<T>>;\n" +
			"interface Assertion<R = void, T = unknown> { toBe(x: T): R; rejects: PromisifyAssertion<unknown>; }\n" +
			"declare function expect<T>(x: T): Assertion<void, T>;\n" +
			"export { Assertion, expect };\n",
		"node_modules/testlib/snapshot.d.ts": "export {};\n" +
			"declare module 'testlib' {\n" +
			"  interface Assertion<R, T> { toMatchInlineSnapshot(snapshot?: string): R; }\n" +
			"  interface Extra { z: boolean }\n" +
			"}\n",
		"main.ts": "import { expect, type Extra } from 'testlib';\n" +
			"expect(1).toMatchInlineSnapshot();\n" +
			"expect(Promise.resolve(1)).rejects.toMatchInlineSnapshot();\n" +
			"const e: Extra = { z: true };\n" +
			"const bad: number = expect(1).toMatchInlineSnapshot();\n",
	}
	for p, content := range files {
		full := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}

	p := NewPaserati()
	p.AddResolver(nodemodules.NewResolver(nodemodules.Options{Mode: nodemodules.Types}))
	var got []string
	for _, r := range p.CheckFiles([]string{"main.ts"}) {
		for _, d := range r.Diagnostics {
			got = append(got, d.Code()+" "+d.Message())
		}
	}
	want := "TS2322 Type 'void' is not assignable to type 'number'."
	if len(got) != 1 || got[0] != want {
		t.Errorf("diagnostics = %q, want only %q", got, want)
	}
}

// TestCheckFilesJSX checks JSX against a React-shaped declaration package:
// `export = React` with the JSX namespace nested in it, an interface that a
// class of the same name merges into, a generic component inferred from its
// attributes, and tsc's codes for attribute mismatches.
func TestCheckFilesJSX(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"node_modules/react/package.json": `{"types":"index.d.ts"}`,
		"node_modules/react/index.d.ts": "export = React;\n" +
			"declare namespace React {\n" +
			"  type ReactNode = string | number | boolean | null | undefined | JSX.Element | ReactNode[];\n" +
			"  interface Attributes { key?: string | number }\n" +
			"  interface Component<P = {}, S = {}, SS = any> {}\n" +
			"  class Component<P, S> { constructor(props: P); readonly props: Readonly<P>; render(): ReactNode; }\n" +
			"  namespace JSX {\n" +
			"    interface Element { type: any }\n" +
			"    interface ElementAttributesProperty { props: {} }\n" +
			"    interface ElementChildrenAttribute { children: {} }\n" +
			"    interface IntrinsicAttributes extends React.Attributes {}\n" +
			"    interface IntrinsicElements { div: { className?: string; children?: ReactNode; onClick?: (e: { x: number }) => void } }\n" +
			"  }\n" +
			"}\n",
		"main.tsx": "import * as React from 'react';\n" +
			"function Hello(props: { name: string; children?: React.ReactNode }) { return <div className=\"h\">{props.name}</div>; }\n" +
			"class Klass extends React.Component<{ title: string }> { render() { return <div>{this.props.title}</div>; } }\n" +
			"function List<T>(props: { items: T[]; render: (item: T) => string }) { return <div />; }\n" +
			"const ok = <>\n" +
			"  <Hello name=\"a\" key=\"k\" data-x=\"1\">text {1}</Hello>\n" +
			"  <Klass title=\"t\" />\n" +
			"  <List items={[1, 2]} render={(n) => n.toFixed(1)} />\n" +
			"  <div onClick={(e) => e.x.toFixed()} />\n" +
			"</>;\n" +
			"const a = <Hello />;\n" +
			"const b = <Hello name={1} />;\n" +
			"const c = <Hello name=\"x\" extra />;\n" +
			"const d = <span />;\n",
	}
	for p, content := range files {
		full := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}

	p := NewPaserati()
	p.AddResolver(nodemodules.NewResolver(nodemodules.Options{Mode: nodemodules.Types}))
	var got []string
	for _, r := range p.CheckFiles([]string{"main.tsx"}) {
		for _, d := range r.Diagnostics {
			got = append(got, fmt.Sprintf("%d:%d %s", d.Pos().Line, d.Pos().Column, d.Code()))
		}
	}
	want := []string{"11:12 TS2741", "12:18 TS2322", "13:27 TS2322", "14:12 TS2339"}
	if strings.Join(got, ", ") != strings.Join(want, ", ") {
		t.Errorf("diagnostics = %q, want %q", got, want)
	}
}

// Ambient module declarations in a types package (@types/node style): an
// import names the module a script file's `declare module "m"` declares,
// declarations of one module merge across files, a body's imports reach
// modules declared in files referenced after it, and export= of a namespace
// merged with a const is the const.
func TestCheckFilesAmbientModules(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"node_modules/@types/node/package.json": `{"types":"index.d.ts"}`,
		"node_modules/@types/node/index.d.ts": "/// <reference path=\"events.d.ts\" />\n" +
			"/// <reference path=\"net.d.ts\" />\n" +
			"/// <reference path=\"path.d.ts\" />\n",
		"node_modules/@types/node/events.d.ts": "declare module \"events\" {\n" +
			"  import { Socket } from \"node:net\";\n" +
			"  class EventEmitter { on(e: string): this; sock: Socket; }\n" +
			"  export { EventEmitter };\n" +
			"}\n" +
			"declare module \"node:events\" { export * from \"events\"; }\n",
		"node_modules/@types/node/net.d.ts": "declare module \"net\" {\n" +
			"  class Socket { remote: string; }\n" +
			"}\n" +
			"declare module \"net\" { function connect(): Socket; }\n" +
			"declare module \"node:net\" { export * from \"net\"; }\n",
		"node_modules/@types/node/path.d.ts": "declare module \"path\" {\n" +
			"  namespace path { interface PlatformPath { join(...p: string[]): string } }\n" +
			"  const path: path.PlatformPath;\n" +
			"  export = path;\n" +
			"}\n",
		"main.ts": "import { EventEmitter } from 'node:events';\n" +
			"import { connect } from 'net';\n" +
			"import * as path from 'path';\n" +
			"const a: number = new EventEmitter().sock.remote;\n" +
			"const b: number = connect().remote;\n" +
			"const c: number = path.join('x');\n" +
			"const ok: string = new EventEmitter().on('x').sock.remote;\n",
	}
	for p, content := range files {
		full := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}

	p := NewPaserati()
	p.AddResolver(nodemodules.NewResolver(nodemodules.Options{Mode: nodemodules.Types}))
	var got []string
	for _, r := range p.CheckFilesWithOptions([]string{"main.ts"}, CheckOptions{Types: []string{"node"}, TypesFrom: root}) {
		if r.LoadError != nil {
			t.Fatalf("%s: %v", r.Path, r.LoadError)
		}
		for _, d := range r.Diagnostics {
			got = append(got, fmt.Sprintf("%s %d:%d %s", filepath.Base(r.Path), d.Pos().Line, d.Pos().Column, d.Code()))
		}
	}
	want := []string{"main.ts 4:7 TS2322", "main.ts 5:7 TS2322", "main.ts 6:7 TS2322"}
	if strings.Join(got, ", ") != strings.Join(want, ", ") {
		t.Fatalf("diagnostics = %v, want %v", got, want)
	}
}

// Modules in an import cycle see each other's declarations: the module
// checked first (b) imports from one (a) whose check has not started yet, so
// a is checked ahead of its turn up to its declarations. An interface
// extending a generic a declares later (after its own import of b) waits for
// it, and so does what extends that interface.
func TestCheckFilesImportCycle(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"a.ts": "import { B, makeB, helper } from './b';\n" +
			"export interface A { name: string; b?: B }\n" +
			"export type AKind = 'x' | 'y';\n" +
			"export interface $Type<O = unknown> { _zod: { output: O } }\n" +
			"export class AClass { kind: AKind = 'x'; get(): B { return makeB(); } }\n" +
			"export const a: A = { name: 'a' };\n" +
			"export const h: number = helper();\n",
		"b.ts": "import { A, AKind, AClass, a, $Type } from './a';\n" +
			"export interface B { size: number; owner?: A }\n" +
			"export interface ZType<O = unknown> extends $Type<O> { parse(x: unknown): O }\n" +
			"export interface ZString extends ZType<string> { min(n: number): ZString }\n" +
			"export function makeB(): B { return { size: 1 }; }\n" +
			"export function helper(): number { return new AClass().get().size; }\n" +
			"const bad: AKind = 'z';\n" +
			"const wrong: number = a.name;\n",
		"main.ts": "import './a';\nimport { ZString } from './b';\n" +
			"declare const z: ZString;\nconst out: number = z._zod.output;\n",
	}
	for p, content := range files {
		if err := os.WriteFile(filepath.Join(root, p), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}

	p := NewPaserati()
	var got []string
	for _, r := range p.CheckFilesWithOptions([]string{"main.ts"}, DefaultCheckOptions()) {
		if r.LoadError != nil {
			t.Fatalf("%s: load error: %v", r.Path, r.LoadError)
		}
		for _, d := range r.Diagnostics {
			got = append(got, filepath.Base(r.Path)+" "+d.Code()+" "+d.Message())
		}
	}
	sort.Strings(got)
	want := []string{
		"b.ts TS2322 Type '\"z\"' is not assignable to type 'AKind'.",
		"b.ts TS2322 Type 'string' is not assignable to type 'number'.",
		"main.ts TS2322 Type 'string' is not assignable to type 'number'.",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("diagnostics:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A module first loaded while an import cycle's exports are looked up (t.ts,
// reached from e.ts while m.ts answers for Resp) is checked once they are
// known, not with them still missing (tRPC's transformer.ts against
// rpc/envelopes.ts).
func TestCheckFilesModuleLoadedDuringCycleDeclaration(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"main.ts": "import './m';\n",
		"m.ts":    "import './a';\nexport * from './e';\n",
		"a.ts":    "import type { Resp } from './m';\nexport type A = Resp<number>;\n",
		"e.ts": "import { tv } from './t';\n" +
			"export type Resp<T> = { value: T } | { error: string };\n" +
			"export const ev = tv;\n",
		"t.ts": "import type { Resp } from './m';\n" +
			"export const tv = 1;\n" +
			"const n: number = null as any as Resp<string>;\n",
	}
	for p, content := range files {
		if err := os.WriteFile(filepath.Join(root, p), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}

	p := NewPaserati()
	var got []string
	for _, r := range p.CheckFilesWithOptions([]string{"main.ts"}, DefaultCheckOptions()) {
		if r.LoadError != nil {
			t.Fatalf("%s: load error: %v", r.Path, r.LoadError)
		}
		for _, d := range r.Diagnostics {
			got = append(got, filepath.Base(r.Path)+" "+d.Code()+" "+d.Message())
		}
	}
	sort.Strings(got)
	want := []string{
		"t.ts TS2322 Type '{ value: string; } | { error: string; }' is not assignable to type 'number'.",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("diagnostics:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A class or interface merged with a namespace is imported with it: the
// namespace's types and values come along, also through a re-export, an
// `import * as` and an import alias, and keep their types.
func TestCheckFilesMergedNamespaceExports(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"lib.ts": "export interface Opts { level: Opts.Level }\n" +
			"export namespace Opts { export type Level = 'a' | 'b'; export const Level = { A: 'a' as Level }; }\n" +
			"export class C { x = 1 }\n" +
			"export namespace C { export type F = 1 | 2; export namespace D { export interface G { g: number } } }\n",
		"again.ts": "export { Opts as O, C as K } from './lib';\n",
		"main.ts": "import { Opts, C } from './lib';\n" +
			"import * as M from './lib';\n" +
			"import { O, K } from './again';\n" +
			"import Level = Opts.Level;\n" +
			"const ok: [Opts, Opts.Level, C.F, C.D.G, M.C.D.G, O.Level, K.F, Level] =\n" +
			"  [{ level: 'a' }, Opts.Level.A, 1, { g: 1 }, { g: 2 }, O.Level.A, 2, Level.A];\n" +
			"new C().x; new K().x; M.Opts.Level.A;\n" +
			"const a: C.D.G = { g: '' };\n" +
			"const b: O.Level = 'z';\n" +
			"const c: M.Opts.Nope = 1;\n" +
			"const d: Level = 'z';\n" +
			"Opts.nope;\n",
	}
	for p, content := range files {
		if err := os.WriteFile(filepath.Join(root, p), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range NewPaserati().CheckFiles([]string{"main.ts"}) {
		for _, d := range r.Diagnostics {
			got = append(got, fmt.Sprintf("%d %s", d.Pos().Line, d.Code()))
		}
	}
	want := "8 TS2322, 9 TS2322, 10 TS2694, 11 TS2322, 12 TS2339"
	if strings.Join(got, ", ") != want {
		t.Errorf("diagnostics = %q, want %q", got, want)
	}
}

// `export * as N from "./m"` names m's types too, wherever N is imported or
// exported again, and merges with a type exported as N.
func TestCheckFilesExportStarAs(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"util.ts": "export type Flat<T> = { [K in keyof T]: T[K] };\n" +
			"export interface Box<T> { value: T; self(): this }\n" +
			"export const one = 1;\n",
		"consts.ts": "export const TEA = 0;\nexport const COFFEE = 1;\n",
		"lib.ts": "export * as util from './util';\n" +
			"export type Drink = 0 | 1;\n" +
			"export * as Drink from './consts';\n",
		"again.ts": "export { util as u } from './lib';\nexport * as all from './lib';\n",
		"main.ts": "import { util, Drink } from './lib';\n" +
			"import * as L from './lib';\n" +
			"import { u, all } from './again';\n" +
			"interface Named extends util.Box<number> { name: string }\n" +
			"declare const n: Named;\n" +
			"const ok: [util.Flat<{ a: 1 }>, L.util.Box<string>['value'], u.Box<1>['value'], all.util.Box<2>['value'], Drink, number] =\n" +
			"  [{ a: 1 }, '', 1, 2, Drink.TEA, util.one];\n" +
			"const name: string = n.self().name;\n" +
			"const a: util.Flat<{ a: 1 }> = { a: 2 };\n" +
			"const b: L.util.Box<string>['value'] = 1;\n" +
			"const c: util.Nope = 1;\n" +
			"const d: Drink = 5;\n" +
			"n.self().nope;\n" +
			"util.two;\n" +
			"const e: all.util.Box<2>['value'] = 3;\n",
	}
	for p, content := range files {
		if err := os.WriteFile(filepath.Join(root, p), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range NewPaserati().CheckFiles([]string{"main.ts"}) {
		for _, d := range r.Diagnostics {
			got = append(got, fmt.Sprintf("%d %s", d.Pos().Line, d.Code()))
		}
	}
	want := "9 TS2322, 10 TS2322, 11 TS2694, 12 TS2322, 13 TS2339, 14 TS2339, 15 TS2322"
	if strings.Join(got, ", ") != want {
		t.Errorf("diagnostics = %q, want %q", got, want)
	}
}

// TestCheckMatchesTsc checks the programs in testdata/tsc against the errors
// tsc 6.0.3 (--strict, target and module esnext) reports for them, kept next
// to each as "line code". A program whose first line is "// @unused" is
// checked with --noUnusedLocals and --noUnusedParameters.
func TestCheckMatchesTsc(t *testing.T) {
	programs, err := filepath.Glob("testdata/tsc/*.ts")
	if err != nil || len(programs) == 0 {
		t.Fatalf("no programs: %v", err)
	}
	for _, program := range programs {
		t.Run(filepath.Base(program), func(t *testing.T) {
			want, err := os.ReadFile(strings.TrimSuffix(program, ".ts") + ".errors")
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			source, err := os.ReadFile(program)
			if err != nil {
				t.Fatal(err)
			}
			opts := DefaultCheckOptions()
			if strings.HasPrefix(string(source), "// @unused\n") {
				opts.NoUnusedLocals, opts.NoUnusedParameters = true, true
			}
			for _, r := range NewPaserati().CheckFilesWithOptions([]string{program}, opts) {
				for _, d := range r.Diagnostics {
					got = append(got, fmt.Sprintf("%d %s", d.Pos().Line, d.Code()))
				}
			}
			lines := strings.Split(strings.TrimSpace(string(want)), "\n")
			if len(want) == 0 {
				lines = nil
			}
			slices.Sort(got)
			slices.Sort(lines)
			if !slices.Equal(got, lines) {
				t.Errorf("errors = %q, tsc reports %q", got, lines)
			}
		})
	}
}

// Two modules importing each other's interfaces: what a mapped type is asked
// about an interface must not be remembered from before its members and
// bases were in. The errors are tsc's.
func TestCheckInterfacesInImportCycle(t *testing.T) {
	want := map[string]string{
		"a.ts": "8 TS2322, 10 TS2322, 11 TS2339, 14 TS2322",
		"b.ts": "7 TS2322, 9 TS2322, 12 TS2322",
	}
	for _, r := range NewPaserati().CheckFiles([]string{"testdata/tsc_cycle/a.ts", "testdata/tsc_cycle/b.ts"}) {
		var got []string
		for _, d := range r.Diagnostics {
			got = append(got, fmt.Sprintf("%d %s", d.Pos().Line, d.Code()))
		}
		name := filepath.Base(r.Path)
		if strings.Join(got, ", ") != want[name] {
			t.Errorf("%s: errors = %q, tsc reports %q", name, got, want[name])
		}
		delete(want, name)
	}
	if len(want) > 0 {
		t.Errorf("not checked: %v", want)
	}
}

// TestCheckImportCycles checks the programs in testdata/tsc_cycles, modules
// that import each other, against the errors tsc reports for them ("file line
// code" in the directory's errors file), started from every module: which one
// is checked first decides what the others can see of it.
func TestCheckImportCycles(t *testing.T) {
	dirs, err := filepath.Glob("testdata/tsc_cycles/*")
	if err != nil || len(dirs) == 0 {
		t.Fatal("no programs", err)
	}
	for _, dir := range dirs {
		files, err := filepath.Glob(filepath.Join(dir, "*.ts"))
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(dir, "errors"))
		if err != nil {
			t.Fatal(err)
		}
		want := strings.TrimSpace(string(data))
		for _, order := range checkOrders(files) {
			names := make([]string, len(order))
			for i, f := range order {
				names[i] = filepath.Base(f)
			}
			t.Run(filepath.Base(dir)+"/"+strings.Join(names, ","), func(t *testing.T) {
				var got []string
				for _, r := range NewPaserati().CheckFiles(order) {
					if r.LoadError != nil {
						t.Fatal(r.LoadError)
					}
					for _, d := range r.Diagnostics {
						got = append(got, fmt.Sprintf("%s %d %s", filepath.Base(r.Path), d.Pos().Line, d.Code()))
					}
				}
				wanted := strings.Split(want, "\n")
				slices.Sort(got)
				slices.Sort(wanted)
				if got = slices.Compact(got); !slices.Equal(got, wanted) {
					t.Errorf("errors:\n%s\ntsc reports:\n%s", strings.Join(got, "\n"), strings.Join(wanted, "\n"))
				}
			})
		}
	}
}

// checkOrders is every order of up to three files; of more, the given one,
// its reverse, and each file moved to the front.
func checkOrders(files []string) [][]string {
	if len(files) <= 1 {
		return [][]string{files}
	}
	var orders [][]string
	for i := range files {
		rest := slices.Delete(slices.Clone(files), i, i+1)
		if len(files) > 3 {
			orders = append(orders, append([]string{files[i]}, rest...))
			continue
		}
		for _, tail := range checkOrders(rest) {
			orders = append(orders, append([]string{files[i]}, tail...))
		}
	}
	if len(files) > 3 {
		reversed := slices.Clone(files)
		slices.Reverse(reversed)
		orders = append(orders, reversed)
	}
	return orders
}
