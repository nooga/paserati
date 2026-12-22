package driver

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/modules"
	"github.com/nooga/paserati/pkg/vm"
)

// What a host can do in its module resolver (#792).

// hostResolver is a RequestResolver over in-memory modules that answers for
// every specifier. A module it does not have is refused with an Error
// carrying a code, and so is what check rejects.
type hostResolver struct {
	vm       *vm.VM
	mods     map[string]string
	check    func(req modules.ImportRequest) string
	requests []string
	refusals []vm.Value
}

func (r *hostResolver) Name() string                { return "host" }
func (r *hostResolver) CanResolve(spec string) bool { return true }
func (r *hostResolver) Priority() int               { return -10 }

func (r *hostResolver) Resolve(spec, from string) (*modules.ResolvedModule, error) {
	return nil, fmt.Errorf("Resolve called for %s", spec)
}

func (r *hostResolver) ResolveImport(req modules.ImportRequest) (*modules.ResolvedModule, error) {
	attrs := make([]string, 0, len(req.Attributes))
	for k, v := range req.Attributes {
		attrs = append(attrs, k+"="+v)
	}
	sort.Strings(attrs)
	seen := fmt.Sprintf("%s from %s [%s]", req.Specifier, filepath.Base(req.Referrer), strings.Join(attrs, " "))
	if req.Dynamic {
		seen += " dynamic"
	}
	r.requests = append(r.requests, seen)

	if r.check != nil {
		if code := r.check(req); code != "" {
			return nil, r.refuse(code)
		}
	}
	src, ok := r.mods[req.Specifier]
	if !ok {
		return nil, r.refuse("ERR_MODULE_NOT_FOUND")
	}
	return &modules.ResolvedModule{
		Specifier:    req.Specifier,
		ResolvedPath: "/host/" + req.Specifier,
		Source:       io.NopCloser(strings.NewReader(src)),
		Resolver:     r.Name(),
	}, nil
}

func (r *hostResolver) refuse(code string) error {
	exc := vm.NewObject(r.vm.ErrorPrototype)
	exc.AsPlainObject().SetOwn("message", vm.String("refused"))
	exc.AsPlainObject().SetOwn("code", vm.String(code))
	r.refusals = append(r.refusals, exc)
	return &modules.ImportError{Thrown: exc}
}

type hostSession struct {
	*Paserati
	host *hostResolver
	log  []string
}

func newHostSession(t *testing.T, mods map[string]string) *hostSession {
	t.Helper()
	p := NewPaserati()
	t.Cleanup(p.Cleanup)
	p.SetSkipTypeCheck(true)
	s := &hostSession{Paserati: p, host: &hostResolver{vm: p.vmInstance, mods: mods}}
	p.AddResolver(s.host)
	p.vmInstance.GlobalObject.SetOwn("log", vm.NewNativeFunction(0, true, "log", func(args []vm.Value) (vm.Value, error) {
		parts := make([]string, len(args))
		for i, a := range args {
			parts[i] = a.ToString()
		}
		s.log = append(s.log, strings.Join(parts, " "))
		return vm.Undefined, nil
	}))
	return s
}

func (s *hostSession) run(entry string) []errors.PaseratiError {
	_, errs := s.RunCode(entry, RunOptions{ModuleName: "/host/entry.js", Filename: "/host/entry.js"})
	s.vmInstance.DrainUntilIdle()
	return errs
}

func (s *hostSession) wantLog(t *testing.T, want string) {
	t.Helper()
	if got := strings.Join(s.log, ", "); got != want {
		t.Errorf("log = %q, want %q", got, want)
	}
}

// wantUncaught checks that errs is the exception the host refused with.
func (s *hostSession) wantUncaught(t *testing.T, errs []errors.PaseratiError) {
	t.Helper()
	if len(errs) != 1 || len(s.host.refusals) != 1 {
		t.Fatalf("errs = %v after %d refusals, want one of each", errs, len(s.host.refusals))
	}
	re, ok := errs[0].(*errors.RuntimeError)
	if !ok {
		t.Fatalf("error is a %T, want *errors.RuntimeError: %v", errs[0], errs[0])
	}
	if got, ok := re.Thrown.(vm.Value); !ok || !got.Is(s.host.refusals[0]) {
		t.Errorf("Thrown = %v, want the host's exception", re.Thrown)
	}
}

func TestResolverSeesTheWholeRequest(t *testing.T) {
	s := newHostSession(t, map[string]string{
		"dep":  `export const x = 1;`,
		"all":  `export * from "leaf" with { kind: "star" };`,
		"leaf": `export const y = 2;`,
	})
	errs := s.run(`
		import { x } from "dep" with { kind: "a", mode: "b" };
		export { x as z } from "dep" with { kind: "named" };
		import { y } from "all";
		log(x, y);
		await import("dep");
		await import("dep", { with: { kind: "late" } });`)
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	s.wantLog(t, "1 2")
	got := s.host.requests
	sort.Strings(got)
	want := []string{
		`all from entry.js []`,
		`dep from entry.js [] dynamic`,
		`dep from entry.js [kind=a mode=b]`,
		`dep from entry.js [kind=late] dynamic`,
		`dep from entry.js [kind=named]`,
		`leaf from all [kind=star]`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("requests:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestJSONAndCodeOfOneFileAreTwoModules(t *testing.T) {
	s := newHostSession(t, map[string]string{"data": `[1, 2]`})
	errs := s.run(`
		import json from "data" with { type: "json" };
		import * as code from "data";
		log(json.length, Object.keys(code).length);
		const again = await import("data", { with: { type: "json" } });
		log(again.default === json, (await import("data")) === code);`)
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	s.wantLog(t, "2 0, true true")
}

func TestHostChecksAttributes(t *testing.T) {
	check := func(req modules.ImportRequest) string {
		for k := range req.Attributes {
			if k != "type" {
				return "ERR_IMPORT_ATTRIBUTE_UNSUPPORTED"
			}
		}
		if strings.HasSuffix(req.Specifier, ".json") && req.Attributes["type"] != "json" {
			return "ERR_IMPORT_ATTRIBUTE_MISSING"
		}
		return ""
	}
	mods := map[string]string{"a.json": `{"v": 7}`, "a": `export default 1;`}

	t.Run("import()", func(t *testing.T) {
		s := newHostSession(t, mods)
		s.host.check = check
		errs := s.run(`
			const code = (p) => p.then((m) => m.default.v ?? m.default, (e) => e.code);
			log(await code(import("a.json")));
			log(await code(import("a.json", { with: { type: "json" } })));
			log(await code(import("a.json")));
			log(await code(import("a", { with: { kind: "x" } })));
			log(await code(import("a")));`)
		if len(errs) > 0 {
			t.Fatal(errs)
		}
		s.wantLog(t, "ERR_IMPORT_ATTRIBUTE_MISSING, 7, ERR_IMPORT_ATTRIBUTE_MISSING, ERR_IMPORT_ATTRIBUTE_UNSUPPORTED, 1")
	})
	for name, entry := range map[string]string{
		"missing":     `log("ran"); import a from "a.json";`,
		"unsupported": `log("ran"); import a from "a" with { kind: "x" };`,
		"re-export":   `log("ran"); export * from "a.json";`,
	} {
		t.Run(name, func(t *testing.T) {
			s := newHostSession(t, mods)
			s.host.check = check
			s.wantUncaught(t, s.run(entry))
			s.wantLog(t, "")
		})
	}
}

func TestRefusedModuleStopsTheProgramBeforeItRuns(t *testing.T) {
	mods := map[string]string{
		"a":    `log("a ran");`,
		"deep": `import "a"; import "deeper";`, "deeper": `export * from "missing";`,
	}
	for name, entry := range map[string]string{
		"import":        `import "a"; import "missing"; log("entry");`,
		"named import":  `import "a"; import { x } from "missing"; log(x);`,
		"json import":   `import "a"; import x from "missing" with { type: "json" }; log(x);`,
		"export from":   `import "a"; export { x } from "missing";`,
		"export all":    `import "a"; export * from "missing";`,
		"export all as": `import "a"; export * as ns from "missing";`,
		"transitive":    `import "a"; import "deep"; log("entry");`,
	} {
		t.Run(name, func(t *testing.T) {
			s := newHostSession(t, mods)
			s.wantUncaught(t, s.run(entry))
			s.wantLog(t, "")
		})
	}
	t.Run("entry module", func(t *testing.T) {
		s := newHostSession(t, map[string]string{"entry": `import "a"; import "missing";`, "a": `log("a ran");`})
		_, loadErrs, errs := s.RunModuleWithValue("entry")
		if len(loadErrs) > 0 {
			t.Fatalf("load errors: %v", loadErrs)
		}
		s.wantUncaught(t, errs)
		s.wantLog(t, "")
	})
	t.Run("the entry itself", func(t *testing.T) {
		s := newHostSession(t, nil)
		_, _, errs := s.RunModuleWithValue("missing")
		s.wantUncaught(t, errs)
	})
}

func TestImportRejectsWithTheHostsException(t *testing.T) {
	s := newHostSession(t, map[string]string{
		"a":   `log("a ran");`,
		"bad": `import "a"; import "missing"; import "also bad";`, "also bad": `import "missing";`,
	})
	errs := s.run(`
		for (const spec of ["missing", "bad"]) {
			try { await import(spec); } catch (e) { log(e.code, e instanceof Error); }
		}`)
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	s.wantLog(t, "ERR_MODULE_NOT_FOUND true, ERR_MODULE_NOT_FOUND true")
}

func TestThrownPrimitiveFromResolver(t *testing.T) {
	s := newHostSession(t, nil)
	s.host.check = func(modules.ImportRequest) string { return "" }
	s.AddResolver(&primitiveResolver{})
	if errs := s.run(`await import("x").then(() => log("no"), (e) => log(typeof e, e));`); len(errs) > 0 {
		t.Fatal(errs)
	}
	s.wantLog(t, "undefined undefined")
}

// primitiveResolver refuses everything with undefined.
type primitiveResolver struct{ hostResolver }

func (r *primitiveResolver) Priority() int { return -20 }
func (r *primitiveResolver) ResolveImport(modules.ImportRequest) (*modules.ResolvedModule, error) {
	return nil, fmt.Errorf("wrapped: %w", &modules.ImportError{Thrown: vm.Undefined})
}

func TestFailedLoadIsTriedAgain(t *testing.T) {
	t.Run("host resolver", func(t *testing.T) {
		mods := map[string]string{"importer": `export { v } from "later";`}
		s := newHostSession(t, mods)
		s.vmInstance.GlobalObject.SetOwn("create", vm.NewNativeFunction(1, false, "create", func(args []vm.Value) (vm.Value, error) {
			mods["later"] = args[0].ToString()
			return vm.Undefined, nil
		}))
		errs := s.run(`
			const get = (spec) => import(spec).then((m) => m.v, (e) => e.code ?? e.name);
			log(await get("later"), await get("importer"));
			create("export const v = ;");
			log(await get("later"), await get("importer"));
			create("export const v = 3;");
			log(await get("later"), await get("importer"));
			create("export const v = 4;");
			log(await get("later"), await get("importer"));`)
		if len(errs) > 0 {
			t.Fatal(errs)
		}
		s.wantLog(t, "ERR_MODULE_NOT_FOUND ERR_MODULE_NOT_FOUND, SyntaxError SyntaxError, 3 3, 3 3")
	})
	t.Run("file system", func(t *testing.T) {
		dir := t.TempDir()
		write := func(name, src string) {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		write("importer.mjs", `export { v } from "./later.mjs";`)
		p := NewPaserati()
		defer p.Cleanup()
		p.SetSkipTypeCheck(true)
		p.vmInstance.GlobalObject.SetOwn("create", vm.NewNativeFunction(0, false, "create", func([]vm.Value) (vm.Value, error) {
			write("later.mjs", `export const v = 3;`)
			return vm.Undefined, nil
		}))
		write("entry.mjs", `
			const get = (spec) => import(spec).then((m) => m.v, () => "failed");
			globalThis.out = [await get("./later.mjs"), await get("./importer.mjs")];
			create();
			out.push(await get("./later.mjs"), await get("./importer.mjs"));`)
		if _, loadErrs, errs := p.RunModuleWithValue(filepath.Join(dir, "entry.mjs")); len(loadErrs)+len(errs) > 0 {
			t.Fatal(loadErrs, errs)
		}
		v, errs := p.RunString(`out.join()`)
		if len(errs) > 0 || v.ToString() != "failed,failed,3,3" {
			t.Errorf("got %s %v, want failed,failed,3,3", v.ToString(), errs)
		}
	})
	t.Run("failed entry", func(t *testing.T) {
		mods := map[string]string{}
		s := newHostSession(t, mods)
		if errs := s.run(`import { v } from "later"; log(v);`); len(errs) == 0 {
			t.Fatal("no error for a missing module")
		}
		mods["later"] = `export const v = 3;`
		if errs := s.run(`import { v } from "later"; log(v);`); len(errs) > 0 {
			t.Fatal(errs)
		}
		s.wantLog(t, "3")
	})
}

// plainResolver is a ModuleResolver as they were before RequestResolver.
type plainResolver struct {
	calls int
	mods  map[string]string
}

func (r *plainResolver) Name() string           { return "plain" }
func (r *plainResolver) CanResolve(string) bool { return true }
func (r *plainResolver) Priority() int          { return -5 }
func (r *plainResolver) Resolve(spec, from string) (*modules.ResolvedModule, error) {
	r.calls++
	src, ok := r.mods[spec]
	if !ok {
		return nil, fmt.Errorf("plain: no %s", spec)
	}
	return &modules.ResolvedModule{Specifier: spec, ResolvedPath: "/plain/" + spec, Source: io.NopCloser(strings.NewReader(src))}, nil
}

func TestPlainResolverStillWorks(t *testing.T) {
	first := &plainResolver{}
	second := &plainResolver{mods: map[string]string{"m": `export default 5;`, "d.json": `{"v": 6}`, "d.json?q": `export default {v: 7};`}}
	p := NewPaserati()
	defer p.Cleanup()
	p.SetSkipTypeCheck(true)
	p.AddResolver(first)
	p.AddResolver(second)
	v, errs := p.RunString(`
		import m from "m";
		import d from "d.json" with { type: "json" };
		const code = await import("m", { with: { kind: "x" } }).catch((e) => e.name);
		const missing = await import("missing").catch((e) => e.name);
		const asCode = await Promise.all([import("d.json?q"), import("d.json?q", { with: { type: "json" } })]);
		[m, d.v, code, missing, asCode[0] === asCode[1], asCode[1].default.v].join();`)
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	// An ordinary error passes the request on to the next resolver, and the
	// engine checks the attributes. import() takes what the resolver returns
	// for JSON as it is, since the resolver may have made a program of it.
	if got := v.ToString(); got != "5,6,SyntaxError,Error,true,7" {
		t.Errorf("got %s", got)
	}
	if first.calls == 0 {
		t.Error("the first resolver was not asked")
	}
}
