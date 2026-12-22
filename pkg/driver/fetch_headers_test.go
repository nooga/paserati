package driver

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestFetchForwardsRealHeadersInstance is a regression test for #237: a
// real Headers object's data lives behind every accessor (.get/.set/
// .append/etc) installed non-enumerable via SetOwnNonEnumerable (see
// createHeadersObject in pkg/builtins/fetch_init.go), so Object.keys()/
// OwnKeys() on it is always empty. fetch()'s request builder used to read
// init.headers purely via OwnKeys(), which works for a plain object
// literal like { "X-Foo": "bar" } but silently drops every header set
// through the real Headers API - new Headers(), .set(), .append() - so
// fetch(url, { headers: new Headers() }) sent none of them, and the server
// saw only Go's own http.Client defaults.
func TestFetchForwardsRealHeadersInstance(t *testing.T) {
	var gotAuth, gotCustom string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotCustom = r.Header.Get("X-Custom")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	p := NewPaserati()
	p.SetSkipTypeCheck(true)

	script := `
		async function run() {
			const h = new Headers();
			h.set("Authorization", "Bearer secret123");
			h.append("X-Custom", "hello");
			await fetch("` + server.URL + `", { headers: h });
		}
		await run();
	`

	_, errs := p.RunCode(script, RunOptions{})
	if len(errs) > 0 {
		t.Fatalf("script failed: %v", errs[0])
	}

	if gotAuth != "Bearer secret123" {
		t.Fatalf("Authorization header = %q, want %q (a real Headers instance's data was dropped)", gotAuth, "Bearer secret123")
	}
	if gotCustom != "hello" {
		t.Fatalf("X-Custom header = %q, want %q (a real Headers instance's data was dropped)", gotCustom, "hello")
	}
}

// TestHeadersConstructorAcceptsExistingHeadersInstance covers the same
// OwnKeys()-blindness bug (#237) in the Headers constructor itself:
// new Headers(anotherHeadersInstance) must copy the source's entries, not
// silently produce an empty Headers object.
func TestHeadersConstructorAcceptsExistingHeadersInstance(t *testing.T) {
	p := NewPaserati()
	p.SetSkipTypeCheck(true)

	script := `
		const src = new Headers();
		src.set("X-Test", "abc");
		const copy = new Headers(src);
		copy.get("X-Test");
	`

	result, errs := p.RunCode(script, RunOptions{})
	if len(errs) > 0 {
		t.Fatalf("script failed: %v", errs[0])
	}
	if result.ToString() != "abc" {
		t.Fatalf("copy.get(\"X-Test\") = %q, want %q", result.ToString(), "abc")
	}
}

// TestFetchHeadersOnTheWire covers the headers of a real exchange (#785):
// what an iterable init sends, bytes above 0x7F both ways, and the headers
// of the response, which cannot be changed.
func TestFetchHeadersOnTheWire(t *testing.T) {
	var got http.Header
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header
		w.Header().Add("Set-Cookie", "a=1")
		w.Header().Add("Set-Cookie", "b=2")
		w.Header().Set("X-Latin", "caf\xe9")
	}))
	defer server.Close()

	p := NewPaserati()
	defer p.Cleanup()
	p.SetSkipTypeCheck(true)
	v, errs := p.RunCode(`
		function* pairs() { yield ["X-A", "1"]; yield ["x-a", "2"]; yield ["X-Latin", "caf\u00e9"]; }
		const { headers } = await fetch("`+server.URL+`", { headers: pairs() });
		let guard = "none";
		try { headers.set("a", "1"); } catch (e) { guard = e.name; }
		const bad = await fetch("`+server.URL+`", { headers: { "a b": "1" } }).catch((e) => e.name);
		[headers.getSetCookie().join("|"), headers.get("x-latin") === "caf\u00e9",
			headers instanceof Headers, guard, bad, headers.get("Nope")].join();
	`, RunOptions{})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	if want := "a=1|b=2,true,true,TypeError,TypeError,"; v.ToString() != want {
		t.Errorf("got %q, want %q", v.ToString(), want)
	}
	if a := got.Values("X-A"); len(a) != 2 || a[0] != "1" || a[1] != "2" {
		t.Errorf("X-A = %q", a)
	}
	if l := got.Get("X-Latin"); l != "caf\xe9" {
		t.Errorf("X-Latin = %q", l)
	}
}

// TestHeadersOfAnotherRealm: each realm has its own Headers.
func TestHeadersOfAnotherRealm(t *testing.T) {
	p := NewPaserati()
	defer p.Cleanup()
	p.SetSkipTypeCheck(true)
	other, err := p.NewContext()
	if err != nil {
		t.Fatal(err)
	}
	p.vmInstance.GlobalObject.SetOwn("other", other.Global())
	v, errs := p.RunCode(`
		const h = new other.Headers({ A: "1" });

		[h instanceof other.Headers, h instanceof Headers,
			new Headers(h).get("a"), new Headers() instanceof Headers].join();
	`, RunOptions{})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	if want := "true,false,1,true"; v.ToString() != want {
		t.Errorf("got %q, want %q", v.ToString(), want)
	}
}
