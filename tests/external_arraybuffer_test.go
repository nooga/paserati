package tests

import (
	"testing"

	"github.com/nooga/paserati/pkg/driver"
	"github.com/nooga/paserati/pkg/vm"
)

// An external ArrayBuffer is the host's own bytes: writes on either side are
// seen by the other, the host can detach it, and JS can't transfer it away.
func TestExternalArrayBuffer(t *testing.T) {
	host := []byte{1, 2, 3, 4}
	p := driver.NewPaserati()
	buf := vm.NewExternalArrayBuffer(host)
	g, errs := p.RunString("globalThis")
	if len(errs) > 0 {
		t.Fatal(errs[0])
	}
	g.AsPlainObject().SetOwn("buf", buf)

	run := func(code string) string {
		t.Helper()
		v, errs := p.RunString("const buf = (globalThis as any).buf;\n" + code)
		if len(errs) > 0 {
			t.Fatalf("%s: %v", code, errs[0])
		}
		return v.ToString()
	}

	if got := run(`const v = new Uint8Array(buf); v[1] = 20; v[0] + "," + buf.byteLength`); got != "1,4" {
		t.Fatalf("JS read = %q, want 1,4", got)
	}
	if host[1] != 20 {
		t.Fatalf("JS write did not reach the host's bytes: %v", host)
	}
	host[2] = 30
	if got := run(`String(new Uint8Array(buf)[2])`); got != "30" {
		t.Fatalf("host write not seen by JS: %q", got)
	}
	for _, m := range []string{"transfer", "transferToFixedLength"} {
		got := run(`(() => { try { buf.` + m + `(); return "allowed" } catch (e) { return e.constructor.name } })()`)
		if got != "TypeError" {
			t.Fatalf("buf.%s() = %q, want TypeError", m, got)
		}
	}
	if got := run(`String(buf.detached)`); got != "false" {
		t.Fatalf("a refused transfer detached the buffer: detached = %q", got)
	}
	if _, err := buf.AsArrayBuffer().Transfer(-1, true); err == nil {
		t.Fatal("Transfer from Go succeeded; a structuredClone transfer list would move the host's bytes")
	}

	buf.AsArrayBuffer().Detach()
	if got := run(`buf.detached + "," + buf.byteLength`); got != "true,0" {
		t.Fatalf("after Detach: %q, want true,0", got)
	}
	if host[1] != 20 || host[2] != 30 {
		t.Fatalf("Detach changed the host's bytes: %v", host)
	}
}
