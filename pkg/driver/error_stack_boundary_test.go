package driver

import (
	"strings"
	"testing"

	"github.com/nooga/paserati/pkg/vm"
)

// An Error thrown out of a vm.Call reaches the host as a vm.ExceptionError.
// Hosts render it with Value.Inspect (noderati's module loader does) or
// FormatUncaughtCallError; both must show the "Name: message" header and the
// frames, which since the lazy stack accessor are not a data property any
// more ({message: "boom", stack: undefined} was the regression).
func TestErrorThrownThroughNativeBoundaryRendersStack(t *testing.T) {
	cases := []struct {
		name, src, header string
	}{
		{"throw", `function run() { [1].forEach(() => { throw new RangeError("boom") }) }`, "RangeError: boom"},
		{"subclass", `class MyErr extends Error { constructor(m) { super(m); this.name = "MyErr" } }
			function run() { [1].forEach(() => { throw new MyErr("late") }) }`, "MyErr: late"},
		{"overflow", `function f() { f(); return 1 }
			function run() { [1].forEach(() => f()) }`, "RangeError: Maximum call stack size exceeded"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := NewPaserati()
			p.SetSkipTypeCheck(true)
			if _, errs := p.RunString(tc.src + "\nglobalThis.run = run;"); len(errs) > 0 {
				t.Fatalf("setup failed: %v", errs)
			}
			vmInst := p.GetVM()
			run, err := vmInst.GetProperty(vm.NewValueFromPlainObject(vmInst.GlobalObject), "run")
			if err != nil {
				t.Fatal(err)
			}
			_, err = vmInst.Call(run, vm.Undefined, nil)
			ee, ok := err.(vm.ExceptionError)
			if !ok {
				t.Fatalf("expected a vm.ExceptionError, got %T %v", err, err)
			}
			rendered := map[string]string{
				"Inspect":                 ee.GetExceptionValue().Inspect(),
				"FormatUncaughtCallError": vmInst.FormatUncaughtCallError(err),
			}
			for how, text := range rendered {
				if !strings.Contains(text, tc.header) {
					t.Errorf("%s: missing header %q in:\n%s", how, tc.header, text)
				}
				if !strings.Contains(text, "\n    at ") {
					t.Errorf("%s: no stack frame in:\n%s", how, text)
				}
				if strings.Contains(text, "stack: undefined") {
					t.Errorf("%s: rendered the stack accessor as undefined:\n%s", how, text)
				}
			}
			if got := rendered["FormatUncaughtCallError"]; !strings.HasPrefix(got, "Uncaught exception: "+tc.header+"\n") {
				t.Errorf("FormatUncaughtCallError: want the Uncaught exception header first, got:\n%s", got)
			}
		})
	}
}
