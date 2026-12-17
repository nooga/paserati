package driver

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nooga/paserati/pkg/vm"
)

// import.meta is one object per module (ECMA-262 13.3.12.1): every evaluation
// in a module, from any function in it, yields the same object, and each
// module has its own. (paserati#759)
func TestImportMetaIsOneObjectPerModule(t *testing.T) {
	dir := t.TempDir()
	write := func(name, src string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("b.ts", "export function one() { return import.meta; }\nexport function two() { return import.meta; }\n")
	write("entry.ts", `import { one, two } from "./b.ts";
import.meta.x = 1;
[
  import.meta === import.meta,
  one() === two(),
  one() === import.meta,
  import.meta.x,
  one().x,
].join(",")`)

	p := NewPaseratiWithBaseDir(dir)
	p.SetSkipTypeCheck(true)
	val, compileErrs, runtimeErrs := p.RunModuleWithValue("./entry.ts")
	if len(compileErrs) > 0 {
		t.Fatalf("compile errors: %v", compileErrs[0])
	}
	if len(runtimeErrs) > 0 {
		t.Fatalf("runtime errors: %v", runtimeErrs[0])
	}
	if got, want := val.ToString(), "true,true,false,1,"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// The host hook runs once per module, before module code can see the object,
// and receives the module path the loader uses.
func TestImportMetaHostHook(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "entry.ts"), []byte(
		`[import.meta.hooked, typeof import.meta.url, import.meta.resolve("./z")].join(",")`), 0o644); err != nil {
		t.Fatal(err)
	}

	p := NewPaseratiWithBaseDir(dir)
	p.SetSkipTypeCheck(true)
	calls := 0
	var seenPath string
	p.GetVM().SetImportMetaHook(func(modulePath string, meta *vm.DictObject) {
		calls++
		seenPath = modulePath
		meta.SetOwn("hooked", vm.NewString("yes"))
		meta.SetOwn("resolve", vm.NewNativeFunction(1, false, "resolve", func(args []vm.Value) (vm.Value, error) {
			return vm.NewString("resolved:" + args[0].ToString()), nil
		}))
	})

	val, compileErrs, runtimeErrs := p.RunModuleWithValue("./entry.ts")
	if len(compileErrs) > 0 {
		t.Fatalf("compile errors: %v", compileErrs[0])
	}
	if len(runtimeErrs) > 0 {
		t.Fatalf("runtime errors: %v", runtimeErrs[0])
	}
	if got, want := val.ToString(), "yes,string,resolved:./z"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if calls != 1 {
		t.Errorf("hook ran %d times for three accesses, want 1", calls)
	}
	if filepath.Base(seenPath) != "entry.ts" {
		t.Errorf("hook got module path %q, want one ending in entry.ts", seenPath)
	}
}
