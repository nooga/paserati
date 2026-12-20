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
func checkJSFiles(t *testing.T, files map[string]string, entry string) []string {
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
	for _, r := range NewPaserati().CheckFilesWithOptions([]string{entry}, DefaultCheckOptions()) {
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
