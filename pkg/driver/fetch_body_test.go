package driver

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestFetchBodies covers bodies of a real exchange (#798): what is sent, with
// which Content-Type, and a response that is cloned while it arrives.
func TestFetchBodies(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			_, _ = io.WriteString(w, "one ")
			w.(http.Flusher).Flush()
			time.Sleep(30 * time.Millisecond)
			_, _ = io.WriteString(w, "two")
			return
		}
		if r.Header.Get("Content-Type") != "" && strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
			_, _ = io.WriteString(w, "form "+r.FormValue("a"))
			return
		}
		body, _ := io.ReadAll(r.Body)
		_, _ = io.WriteString(w, r.Method+" "+r.Header.Get("Content-Type")+" "+string(body))
	}))
	defer server.Close()

	p := NewPaserati()
	defer p.Cleanup()
	p.SetSkipTypeCheck(true)
	v, errs := p.RunCode(`
		const url = "`+server.URL+`/";
		const out = [];
		const send = async (...args) => out.push(await (await fetch(...args)).text());
		const post = (body, headers) => send(url, { method: "POST", body, headers });
		await send(url);
		await post("s");
		await post(new URLSearchParams({ a: "1 2" }));
		await post(new Uint16Array([0x4241]));
		await post({ a: 1 });
		await post([1], { "Content-Type": "application/json" });
		await post(new Blob(["str"]).stream());
		const form = new FormData();
		form.append("a", "v");
		await post(form);
		const request = new Request(url, { method: "PUT", body: "r" });
		await send(request);
		out.push(request.bodyUsed, await fetch(request).catch((e) => e.name), await fetch().catch((e) => e.name));

		const slow = await fetch(url + "slow");
		const copy = slow.clone();
		out.push(slow.statusText, slow.ok, copy.url === url + "slow");
		const chunks = [];
		for await (const chunk of slow.body) chunks.push(new TextDecoder().decode(chunk));
		out.push(chunks.join(""), await copy.text(), slow.bodyUsed);
		const bodyless = await fetch(url + "slow");
		out.push(await Promise.all([bodyless.text(), bodyless.text().catch((e) => e.name)]));
		out.join("|");
	`, RunOptions{})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	want := strings.Join([]string{
		"GET  ", "POST text/plain;charset=UTF-8 s",
		"POST application/x-www-form-urlencoded;charset=UTF-8 a=1+2", "POST  AB",
		`POST text/plain;charset=UTF-8 {"a":1}`, "POST application/json [1]", "POST  str", "form v",
		"PUT text/plain;charset=UTF-8 r", "true", "TypeError", "TypeError",
		"OK", "true", "true", "one two", "one two", "true", "one two,TypeError",
	}, "|")
	if v.ToString() != want {
		t.Errorf("got  %s\nwant %s", v.ToString(), want)
	}
}
