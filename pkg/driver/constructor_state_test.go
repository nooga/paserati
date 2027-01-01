package driver

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nooga/paserati/pkg/vm"
)

// Code that a native constructor runs is not itself called with `new` (#817),
// whichever way the constructor runs it.
func TestCodeRunByNativeConstructor(t *testing.T) {
	const source = `[typeof String("a"), typeof Number("1"), Symbol("x").toString(), Array(2).length, (() => typeof Boolean(1))()].join()`
	const want = "string,number,Symbol(x),2,boolean"
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "lazy.mjs"), []byte("globalThis.seen = "+source+"; await 0; globalThis.later = "+source), 0o644); err != nil {
		t.Fatal(err)
	}
	p := NewPaseratiWithBaseDir(dir)
	t.Cleanup(p.Cleanup)
	p.SetSkipTypeCheck(true)
	m := p.GetVM()
	construct := func(t *testing.T, body func() error) {
		t.Helper()
		m.CurrentRealm().SetGlobal("Lazy", vm.NewConstructorWithProps(0, false, "Lazy", func([]vm.Value) (vm.Value, error) {
			before := m.GetNewTarget()
			if err := body(); err != nil {
				t.Error(err)
			}
			if !m.IsConstructorCall() || !m.GetNewTarget().Is(before) {
				t.Error("the constructor lost its own state")
			}
			return vm.NewObject(m.ObjectPrototype), nil
		}))
		if _, errs := p.RunString(`new Lazy(); 0`); len(errs) > 0 {
			t.Error(errs[0])
		}
	}
	check := func(t *testing.T, expr string) {
		t.Helper()
		got, errs := p.RunString(expr)
		if len(errs) > 0 {
			t.Fatal(errs[0])
		}
		if got.ToString() != want {
			t.Errorf("%s: got %q, want %q", expr, got.ToString(), want)
		}
	}
	t.Run("script", func(t *testing.T) {
		construct(t, func() error {
			got, errs := p.RunString(source)
			if len(errs) > 0 {
				return errs[0]
			}
			if got.ToString() != want {
				t.Errorf("got %q, want %q", got.ToString(), want)
			}
			return nil
		})
	})
	t.Run("module", func(t *testing.T) {
		construct(t, func() error {
			if _, compileErrs, runErrs := p.RunModuleWithValue("./lazy.mjs"); len(compileErrs)+len(runErrs) > 0 {
				t.Error(compileErrs, runErrs)
			}
			return nil
		})
		check(t, "globalThis.seen")
		check(t, "globalThis.later")
	})
	t.Run("class", func(t *testing.T) {
		class, errs := p.RunString("globalThis.made = undefined; (class { constructor() { globalThis.made = " + source + " } })")
		if len(errs) > 0 {
			t.Fatal(errs[0])
		}
		construct(t, func() error { _, err := m.Construct(class, nil); return err })
		check(t, "globalThis.made")
	})
}
