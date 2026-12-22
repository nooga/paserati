package driver

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// What modules of a cycle see of each other before they have run (#802).
// testdata/modulecycle/node.txt is what `node main.mjs` prints there.
func TestModuleCycleBindings(t *testing.T) {
	dir := "testdata/modulecycle"
	node, err := os.ReadFile(filepath.Join(dir, "node.txt"))
	if err != nil {
		t.Fatal(err)
	}
	// The errors are the same, but not all are worded the same.
	want := regexp.MustCompile(`(ns .*ReferenceError: )(\w+) is not defined`).ReplaceAllString(string(node), "${1}Cannot access '${2}' before initialization")
	want = strings.NewReplacer(
		"assign => TypeError: Assignment to constant variable.", "assign => TypeError: Assignment to constant variable 'a'",
		"assign var => TypeError: Assignment to constant variable.", "assign var => TypeError: Assignment to constant variable 'v'",
		"Cannot assign to property 'a' of [object Module]", "Cannot assign to read only property 'a' of object '[object Module]'",
	).Replace(want)

	for _, entry := range []string{"./main.mjs", "./indirect.mjs"} {
		t.Run(entry, func(t *testing.T) {
			p := NewPaseratiWithBaseDir(dir)
			t.Cleanup(p.Cleanup)
			p.SetIgnoreTypeErrors(true)
			p.SetSkipTypeCheck(true)
			if _, compileErrs, runErrs := p.RunModuleWithValue(entry); len(compileErrs)+len(runErrs) > 0 {
				t.Fatalf("%v %v", compileErrs, runErrs)
			}
			got, errs := p.RunScript(`lines.join("\n")`, "lines.js")
			if len(errs) > 0 {
				t.Fatal(errs)
			}
			wantLines, gotLines := strings.Split(strings.TrimSpace(want), "\n"), strings.Split(got.ToString(), "\n")
			for i, line := range wantLines {
				if i >= len(gotLines) || gotLines[i] != line {
					t.Fatalf("line %d: want %s, got %v", i+1, line, gotLines[min(i, len(gotLines)-1):])
				}
			}
			if len(gotLines) != len(wantLines) {
				t.Errorf("got %d lines, want %d", len(gotLines), len(wantLines))
			}
		})
	}
}
