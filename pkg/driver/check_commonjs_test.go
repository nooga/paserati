package driver

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// checkJSFiles type-checks the given files (the first is the entry) and
// returns "file:line code" diagnostics, sorted.
func checkJSFiles(t *testing.T, files map[string]string, entries ...string) []string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	var got []string
	opts := DefaultCheckOptions()
	opts.ScriptsFirst = true
	for _, r := range NewPaserati().CheckFilesWithOptions(entries, opts) {
		if r.LoadError != nil {
			t.Fatalf("load error: %v", r.LoadError)
		}
		for _, d := range r.Diagnostics {
			got = append(got, fmt.Sprintf("%s:%d %s", filepath.Base(r.Path), d.Pos().Line, d.Code()))
		}
	}
	sort.Strings(got)
	return got
}

// require("./m") in a JavaScript file is the module's CommonJS exports: a
// name the module never assigns is TS2339, and the module's own `exports` is
// the object of its `exports.x = v` assignments.
func TestCommonJSRequireTypesModuleExports(t *testing.T) {
	got := checkJSFiles(t, map[string]string{
		"m.js": "exports.add = function () { return 1; };\nexports.n = 1;\nexports.missing1;\n",
		"use.js": "const m = require('./m');\n" +
			"m.add();\n" +
			"m.n.toFixed();\n" +
			"m.nope;\n",
	}, "use.js")
	want := []string{"m.js:3 TS2339", "use.js:4 TS2339"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("diagnostics = %v, want %v", got, want)
	}
}

// A JavaScript script sees the `var`s of scripts checked after it, and
// `ns.p = v` on an undeclared name declares it.
func TestJSScriptGlobalsAndImplicitNamespaces(t *testing.T) {
	got := checkJSFiles(t, map[string]string{
		"a.js": "First.Item = class {};\nns.next = ns.next || {};\nns.next.shared.m = {};\nvar y = Later.value;\nundeclared;\n",
		"b.js": "var First = {};\nvar Later = { value: 1 };\n",
	}, "a.js", "b.js")
	want := []string{"a.js:5 TS2304"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("diagnostics = %v, want %v", got, want)
	}
}

// Members a JavaScript class or constructor function declares: through a
// `var self = this` alias, through `C.prototype.p = v` on a class, and as an
// expando on a global class another file declares.
func TestJSMemberDeclarations(t *testing.T) {
	got := checkJSFiles(t, map[string]string{
		"a.js": "class C {\n  constructor() { var self = this; self.x = 1; }\n}\nC.prototype.late = undefined;\n" +
			"function F() { var that = this; that.y = 2; }\n" +
			"const c = new C();\nc.x; c.late; c.nope;\nconst f = new F();\nf.y; f.nope2;\n",
		"b.js": "C.Inner = class {};\nvar r = C.Inner;\n",
	}, "a.js", "b.js")
	want := []string{"a.js:7 TS2339", "a.js:9 TS2339"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("diagnostics = %v, want %v", got, want)
	}
}

// `module.exports = fn` is the module itself; `module.exports.x = v` adds a
// property to it.
func TestCommonJSModuleExportsFunction(t *testing.T) {
	got := checkJSFiles(t, map[string]string{
		"m.js":   "function donkey() { return 0; }\nfunction funky() { return 1; }\nmodule.exports = donkey;\nmodule.exports.funky = funky;\n",
		"use.js": "const { funky } = require('./m');\nfunky();\nconst d = require('./m');\nd();\nd.funky();\n",
	}, "use.js")
	if len(got) != 0 {
		t.Fatalf("unexpected diagnostics: %v", got)
	}
}
