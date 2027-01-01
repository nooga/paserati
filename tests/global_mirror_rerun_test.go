package tests

import (
	"testing"

	"github.com/nooga/paserati/pkg/driver"
	"github.com/nooga/paserati/pkg/errors"
)

// Re-running a chunk in the same engine skips re-mirroring its vars onto the
// global object when every one is already mirrored. The mirror must still
// follow the slot: after each run globalThis.v and the binding agree, and the
// property stays a non-configurable data property.
func TestGlobalVarMirrorSurvivesRerun(t *testing.T) {
	// The same compiled chunk runs repeatedly, as in a benchmark loop or a
	// host re-evaluating a script; the other steps run as fresh source.
	declare := compileString(t, `var v = 7; function f() { return v; } function inc() { v = v + 1; }`)
	// The other sources reach the binding only through f and inc, compiled in
	// declare: each source is type-checked on its own, and a bare v there
	// would not resolve. inc writes the slot; f reads it.
	const bump = `globalThis.inc();`
	p := driver.NewPaserati()
	steps := []struct {
		rerun bool
		src   string
		want  string
	}{
		{true, "", "7:7:false"},
		{false, bump, "8:8:false"},
		{true, "", "7:7:false"}, // the re-run that skips re-mirroring
		{false, bump, "8:8:false"},
	}
	for i, s := range steps {
		var errs []errors.PaseratiError
		if s.rerun {
			_, errs = p.InterpretChunk(declare)
		} else {
			_, errs = p.RunString(s.src)
		}
		if len(errs) > 0 {
			t.Fatalf("step %d: %v", i, errs)
		}
		got, errs := p.RunString(`var d = Object.getOwnPropertyDescriptor(globalThis, "v")!;
d.value + ":" + globalThis.f() + ":" + d.configurable;`)
		if len(errs) > 0 {
			t.Fatalf("check %d: %v", i, errs)
		}
		if got.ToString() != s.want {
			t.Fatalf("step %d: got %q, want %q", i, got.ToString(), s.want)
		}
	}
}
