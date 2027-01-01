package driver

import (
	"strings"
	"testing"
)

// Parameters with a default in JavaScript: their type is the default's
// unless JSDoc gives one, `[]` is an any[], and a tag goes to the pattern at
// its position.
func TestJSParameterDefaults(t *testing.T) {
	got := checkJSFiles(t, map[string]string{
		"a.js": "function f(n = 1) {\n  return n;\n}\n" +
			"f('x');\nf();\n" +
			"function g(a = []) { a.push(1); }\n" +
			"g(['x']);\n" +
			"/** @param {string} [q] */\nfunction h(q = 5) {}\n" +
			"/** @param {{ a?: number }} options */\nfunction k({ a = 1 } = {}) { a.trim(); }\n" +
			"/** @param {{ a: string }} [options] */\nfunction l({ a = 'a' }) {}\n" +
			"class C { constructor(x = 1) { this.x = x; } }\nnew C('x');\n",
	}, "a.js")
	want := []string{"a.js:11 TS2339", "a.js:13 TS2463", "a.js:15 TS2345", "a.js:4 TS2345", "a.js:6 TS7006", "a.js:9 TS2322"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("diagnostics = %v, want %v", got, want)
	}
}
