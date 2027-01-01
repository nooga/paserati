package main

import (
	"fmt"
	"github.com/nooga/paserati/pkg/tsconfig"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/nooga/paserati/pkg/builtins"
	"github.com/nooga/paserati/pkg/driver"
	errorsPkg "github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/lexer"
	"github.com/nooga/paserati/pkg/parser"
)

// workerReq is one job sent to a worker process.
type workerReq struct {
	Rel    string            `json:"rel"`              // path relative to the conformance dir
	Params map[string]string `json:"params,omitempty"` // the variant
}

// workerResp is what a worker reports back. Scoring happens in the parent.
type workerResp struct {
	Actual      []Diag `json:"actual"`
	ParseErrors int    `json:"parseErrors"`
	Panic       string `json:"panic,omitempty"` // parser or checker panic (with or without parse errors): the test is a failure
	Err         string `json:"err,omitempty"`   // harness-level error (unreadable file, ...)
	Ready       bool   `json:"ready,omitempty"` // handshake sent once by a freshly started worker, before any job
	DurNs       int64  `json:"durNs"`
}

// toDiag converts one of our diagnostics. Columns: Paserati's Position.Column is
// a 1-based rune index within the line; TypeScript's are 1-based UTF-16 code
// units. They coincide except for astral-plane characters (emoji and friends)
// earlier on the same line, which are rare enough in the conformance corpus
// that we do not convert (the full-exact tier is informational anyway).
func toDiag(e errorsPkg.PaseratiError, phase string) Diag {
	code := errorsPkg.TSCode(e)
	if code == "" {
		code = e.Code()
	}
	p := e.Pos()
	return Diag{Line: p.Line, Col: p.Column, Code: code, Msg: e.Message(), Phase: phase}
}

// runJob executes one (test, variant) in this process. It must be called from a
// worker (or a test): a stack overflow here is fatal to the process.
func runJob(conformanceDir string, req workerReq) (resp workerResp) {
	start := time.Now()
	defer func() { resp.DurNs = time.Since(start).Nanoseconds() }()

	content, err := os.ReadFile(filepath.Join(conformanceDir, req.Rel))
	if err != nil {
		resp.Err = fmt.Sprintf("read error: %v", err)
		return
	}
	source := strings.TrimPrefix(string(content), "\xEF\xBB\xBF")
	st := stripDirectives(source)
	if isMultiTest(req.Rel, st) {
		runMultiJob(conformanceDir, req, source, &resp)
		return
	}
	opts := effectiveOptions(st.Options, Variant(req.Params))

	pas := createTscPaserati(opts)
	defer pas.Cleanup()
	// A single-file test may import itself by its file name.
	pas.SetSourceFileName(filepath.Base(req.Rel))
	pas.SetModuleKind(strings.ToLower(strings.TrimSpace(opts["module"])))

	func() {
		defer func() {
			if r := recover(); r != nil {
				resp.Panic = fmt.Sprintf("panic: %v%s", r, panicSite())
			}
		}()
		lx := lexer.NewLexer(st.Source)
		p := parser.NewParser(lx)
		p.SetTscDiagnostics(true)
		p.SetStrictMode(alwaysStrictEnabled(opts))
		p.SetTarget(targetLevel(opts))
		experimental, _ := opts.boolOpt("experimentaldecorators")
		p.SetExperimentalDecorators(experimental)
		pas.SetExperimentalDecorators(experimental)
		prog, parseErrs := p.ParseProgram()
		for _, e := range parseErrs {
			resp.Actual = append(resp.Actual, toDiag(e, "parse"))
		}
		resp.ParseErrors = len(parseErrs)
		if prog == nil {
			return
		}
		pas.SetIsModule(programIsModule(prog))
		if prog.UsesImportMeta {
			// import.meta compiles only in module code.
			pas.EnableModuleMode("")
		}

		// tsc type-checks files with syntax errors and reports both kinds, so we
		// run the checker on the (error-recovered) AST as well. The checker must
		// cope with any partial AST: a panic here is a test failure (status
		// panic, via the recover above) like any other.
		_, checkErrs := pas.CompileProgram(prog)
		for _, e := range checkErrs {
			phase := "check"
			if e.Kind() == "Compile" {
				// Bytecode generation only runs when the checker found nothing. On a
				// recovered AST (parse errors) it chokes on nil nodes and reports
				// "compilation not implemented for <nil>"; that is noise, not a
				// diagnostic tsc would give, so it is dropped there.
				if len(parseErrs) > 0 {
					continue
				}
				phase = "compile"
			}
			resp.Actual = append(resp.Actual, toDiag(e, phase))
		}
		if !st.HasFilename {
			resp.Actual = append(resp.Actual, missingReferenceDiags(st.Source)...)
		}
		resp.Actual = dedupeDiags(resp.Actual)
	}()
	return
}

// panicSite names the innermost Paserati frame of a panic being recovered (call
// it from the deferred recover), so a "checker panicked" record says where.
func panicSite() string {
	pcs := make([]uintptr, 64)
	n := runtime.Callers(3, pcs)
	frames := runtime.CallersFrames(pcs[:n])
	var all []runtime.Frame
	for {
		f, more := frames.Next()
		all = append(all, f)
		if !more {
			break
		}
	}
	// A recover that re-panics (the compiler's does) stacks a second gopanic on
	// top: the faulting frame is the first Paserati frame below the outermost
	// (last listed) runtime.gopanic.
	start := 0
	for i, f := range all {
		if f.Function == "runtime.gopanic" {
			start = i + 1
		}
	}
	// The faulting frame and two callers, which usually name the bad node.
	var site []string
	for _, f := range all[start:] {
		if strings.Contains(f.Function, "github.com/nooga/paserati/pkg/") {
			site = append(site, fmt.Sprintf("%s (%s:%d)", f.Function[strings.LastIndex(f.Function, "/")+1:], filepath.Base(f.File), f.Line))
			if len(site) == 3 {
				break
			}
		}
	}
	if len(site) == 0 {
		return ""
	}
	return " at " + strings.Join(site, " < ")
}

// dedupeDiags drops diagnostics identical to an earlier one (same position,
// code and message), as tsc's sortAndDeduplicateDiagnostics does. The parser
// and checker can both report the same strict-mode error.
func dedupeDiags(ds []Diag) []Diag {
	type key struct {
		file      string
		line, col int
		code, msg string
	}
	seen := make(map[key]bool, len(ds))
	out := ds[:0]
	for _, d := range ds {
		k := key{d.File, d.Line, d.Col, d.Code, d.Msg}
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, d)
	}
	return out
}

func programIsModule(prog *parser.Program) bool {
	if prog.UsesImportMeta {
		return true
	}
	for _, s := range prog.Statements {
		switch s.(type) {
		case *parser.ImportDeclaration, *parser.ExportNamedDeclaration,
			*parser.ExportDefaultDeclaration, *parser.ExportAllDeclaration:
			return true
		}
	}
	return false
}

// createTscPaserati creates a Paserati instance configured for one test variant.
// Every setter the driver exposes for TypeScript compiler options is wired here;
// directives with no setter are reported through unsupportedOptionsFor.
func createTscPaserati(opts Options) *driver.Paserati {
	// tsc's lib has no Paserati namespace or global Type interface.
	var initializers []builtins.BuiltinInitializer
	if !opts.strictFamily("strictbuiltiniteratorreturn") {
		initializers = append(initializers, builtins.LooseIteratorReturn{})
	}
	for _, init := range builtins.GetStandardInitializers() {
		if _, paserati := init.(*builtins.PaseratiInitializer); !paserati {
			initializers = append(initializers, init)
		}
	}
	pas := driver.NewPaseratiWithInitializers(initializers)
	pas.SetAllowTopLevelReturn(false)
	// Type checking is ON - that's what we're testing.
	strictNull := strictNullChecksEnabled(opts)
	pas.SetStrictNullChecks(strictNull)
	pas.SetSkipDefiniteAssignment(!strictNull)
	pas.SetStrictFunctionTypes(strictFunctionTypesEnabled(opts))
	pas.SetSkipStrictPropertyInit(!strictPropertyInitEnabled(opts))
	pas.SetNoImplicitOverride(noImplicitOverrideEnabled(opts))
	pas.SetStrictBindCallApply(opts.strictFamily("strictbindcallapply"))
	pas.SetNoImplicitAny(opts.strictFamily("noimplicitany"))
	pas.SetNoImplicitThis(opts.strictFamily("noimplicitthis"))
	pas.SetUseUnknownInCatchVariables(opts.strictFamily("useunknownincatchvariables"))
	noPropIndex, _ := opts.boolOpt("nopropertyaccessfromindexsignature")
	pas.SetNoPropertyAccessFromIndexSignature(noPropIndex)
	noImplicitReturns, _ := opts.boolOpt("noimplicitreturns")
	pas.SetNoImplicitReturns(noImplicitReturns)
	noFallthrough, _ := opts.boolOpt("nofallthroughcasesinswitch")
	pas.SetNoFallthroughCasesInSwitch(noFallthrough)
	noUnusedLocals, _ := opts.boolOpt("nounusedlocals")
	pas.SetNoUnusedLocals(noUnusedLocals)
	noUnusedParameters, _ := opts.boolOpt("nounusedparameters")
	pas.SetNoUnusedParameters(noUnusedParameters)
	pas.SetTopLevelAwaitDisallowed(topLevelAwaitDisallowed(opts))
	pas.SetAllowUnreachableCode(allowUnreachableCodeEnabled(opts))
	pas.SetTscCompatibleDiagnostics(true)
	pas.SetAlwaysStrict(alwaysStrictEnabled(opts))
	pas.SetUseDefineForClassFields(useDefineForClassFieldsEnabled(opts))
	pas.SetTarget(targetLevel(opts))
	pas.SetDownlevelIteration(downlevelIterationEnabled(opts))
	pas.SetLegacyModuleFormat(legacyModuleFormat(opts))
	pas.SetEmitStandardClassFields(useDefineForClassFieldsEnabled(opts) && targetLevel(opts) >= 2022)
	return pas
}

// strictPropertyInitEnabled gates TS2564. An explicit
// `// @strictPropertyInitialization` directive wins, then `// @strict`; the
// TS 6.0 default is on. TypeScript only reports TS2564 when strictNullChecks is
// also on (it is an error, TS5052, to ask for one without the other).
func strictPropertyInitEnabled(o Options) bool {
	return o.strictFamily("strictpropertyinitialization") && strictNullChecksEnabled(o)
}

// strictNullChecksEnabled gates TS2454 and TS18050. Explicit directive, then `strict`, default on.
func strictNullChecksEnabled(o Options) bool { return o.strictFamily("strictnullchecks") }

func noImplicitOverrideEnabled(o Options) bool {
	v, _ := o.boolOpt("noimplicitoverride")
	return v
}

// allowUnreachableCodeEnabled gates TS2695. Off unless a directive sets it.
func allowUnreachableCodeEnabled(o Options) bool {
	v, _ := o.boolOpt("allowunreachablecode")
	return v
}

// strictFunctionTypesEnabled gates contravariant parameter comparison.
// Explicit directive, then `strict`, default on.
func strictFunctionTypesEnabled(o Options) bool { return o.strictFamily("strictfunctiontypes") }

// alwaysStrictEnabled gates TS1212. Explicit directive, then `strict`, default on.
func alwaysStrictEnabled(o Options) bool { return o.strictFamily("alwaysstrict") }

// useDefineForClassFieldsEnabled: an explicit directive, else on for targets
// from ES2022 (and for the default target, ES2025).
func useDefineForClassFieldsEnabled(o Options) bool {
	if v, set := o.boolOpt("usedefineforclassfields"); set {
		return v
	}
	return targetLevel(o) >= 2022
}

// targetLevel is the variant's --target as a year (esnext and the default,
// ES2025, count as current); es3/es5 are 3 and 5.
// downlevelIterationEnabled reports an explicit `// @downlevelIteration: true`.
func downlevelIterationEnabled(o Options) bool {
	v, set := o.boolOpt("downleveliteration")
	return set && v
}

func targetLevel(o Options) int {
	t, ok := o.singleValue("target")
	if !ok {
		return 2025
	}
	return tsconfig.TargetYear(strings.ToLower(t))
}

// topLevelAwaitDisallowed reports whether an explicit --module and the
// target rule out top-level await.
func topLevelAwaitDisallowed(o Options) bool {
	return driver.TopLevelAwaitDisallowed(strings.ToLower(strings.TrimSpace(o["module"])), targetLevel(o))
}

// legacyModuleFormat is tsc's name for an explicit pre-ES2015 --module.
func legacyModuleFormat(o Options) string {
	return driver.LegacyModuleFormat(strings.ToLower(strings.TrimSpace(o["module"])))
}

var referencePathRe = regexp.MustCompile(`^(\s*///\s*<reference\s+path\s*=\s*["'])([^"']*)["']`)

// missingReferenceDiags reports TS6053 for each `/// <reference path>` of a
// single-file test: its only file is the test itself, so a referenced file
// exists only among the harness's /.lib files.
func missingReferenceDiags(source string) []Diag {
	var out []Diag
	for i, line := range strings.Split(source, "\n") {
		m := referencePathRe.FindStringSubmatch(line)
		if m == nil || strings.HasPrefix(m[2], "/.lib/") {
			continue
		}
		out = append(out, Diag{Line: i + 1, Col: len(m[1]), Code: "TS6053", Msg: fmt.Sprintf("File '%s' not found.", m[2]), Phase: "check"})
	}
	return out
}
