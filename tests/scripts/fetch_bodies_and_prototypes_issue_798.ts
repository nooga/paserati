// expect: ok
// #798: the Content-Type that goes with a body, members on the prototypes of
// Request, Response, Blob, FormData and URLSearchParams, and the types.
const failures: string[] = [];
function same(what: string, got: any, want: any) {
  if (String(got) !== String(want)) failures.push(`${what}: got ${got}, want ${want}`);
}
async function rejection(p: Promise<any>) {
  try {
    await p;
    return "none";
  } catch (e: any) {
    return e.name;
  }
}

// Response.json and redirect take an optional second argument.
const r: Response = Response.json({ a: 1 });
const moved: Response = Response.redirect("http://x.test/a");
same("redirect", [moved.status, moved.headers.get("location"), moved.body], [302, "http://x.test/a", null]);
same("json type", r.headers.get("content-type"), "application/json");
same("json", await r.text(), '{"a":1}');
same("json init", Response.json([undefined], { status: 201, headers: { "content-type": "a/b" } }).headers.get("Content-Type"), "a/b");
same("json toJSON", await Response.json(new Date(0)).text(), '"1970-01-01T00:00:00.000Z"');
try {
  Response.json(undefined);
  failures.push("Response.json(undefined) did not throw");
} catch (e: any) {
  same("json undefined", e.name, "TypeError");
}

// "Extract a body".
const form = new FormData();
form.append('a"\n', "x\ny");
form.append("n", 5);
form.append("f", new Blob(["hi"], { type: "A/B" }), "n.txt");
const text = "text/plain;charset=UTF-8";
const bodies: [string, any, string | null, string][] = [
  ["string", "h\u00e9", text, "h\u00e9"],
  ["empty string", "", text, ""],
  ["number", 5, text, "5"],
  ["params", new URLSearchParams({ a: "1 2", b: "&" }), "application/x-www-form-urlencoded;charset=UTF-8", "a=1+2&b=%26"],
  ["blob", new Blob(["b"], { type: "Image/PNG" }), "image/png", "b"],
  ["blob without type", new Blob(["b"]), null, "b"],
  ["buffer", new Uint8Array([65, 66]).buffer, null, "AB"],
  ["view", new Uint8Array([65, 66, 67, 68]).subarray(1, 3), null, "BC"],
  ["wide view", new Uint16Array([0x4241]), null, "AB"],
  ["null", null, null, ""],
  ["none", undefined, null, ""],
  ["stream", new Blob(["str"]).stream(), null, "str"],
];
for (const [name, body, type, want] of bodies) {
  const streamed = name === "stream";
  const res = new Response(body);
  same(name + " type", res.headers.get("content-type"), type);
  same(name + " body", res.body === null, body == null);
  same(name + " text", await res.text(), want);
  same(name + " used", res.bodyUsed, body != null);
  same(name + " again", await rejection(res.text()), body != null ? "TypeError" : "none");
  if (streamed) continue;
  const req = new Request("http://x.test/", { method: "POST", body });
  same(name + " request type", req.headers.get("content-type"), type);
  same(name + " request text", await req.text(), want);
}
same("given type", new Response("x", { headers: { "Content-Type": "a/b" } }).headers.get("content-type"), "a/b");
same("other headers", [...new Response("x", { headers: { b: "1" } }).headers].join("|"), "b,1|content-type," + text);

const sent = new Response(form);
const boundary = sent.headers.get("content-type")!.split("boundary=")[1];
same(
  "multipart",
  (await sent.clone().text()).split(boundary).join("B"),
  '--B\r\nContent-Disposition: form-data; name="a%22%0D%0A"\r\n\r\nx\r\ny\r\n' +
    '--B\r\nContent-Disposition: form-data; name="n"\r\n\r\n5\r\n' +
    '--B\r\nContent-Disposition: form-data; name="f"; filename="n.txt"\r\nContent-Type: a/b\r\n\r\nhi\r\n--B--\r\n',
);
const back = await sent.formData();
same("formData", [back.get("n"), back.get("f").type, await back.get("f").text()], "5,a/b,hi");
same("formData urlencoded", [...(await new Response(new URLSearchParams("a=1&b=+")).formData())].join("|"), "a,1|b, ");

// Whoever reads the stream uses the body; a clone has its own.
const streamed = new Response("abc");
const copy = streamed.clone();
same("body is one object", streamed.body === streamed.body, true);
const later = streamed.clone();
const reader = streamed.body!.getReader();
same("locked", [streamed.bodyUsed, await rejection(streamed.text())], "false,TypeError");
await reader.read();
same("read", streamed.bodyUsed, true);
same("clones", [await copy.text(), await later.text()], "abc,abc");
const first = new Request("http://x.test/", { method: "POST", body: "q", headers: { a: "1" } });
const second = new Request(first, { headers: { b: "2" } });
same("body moves", [first.bodyUsed, second.method, second.headers.get("a"), await second.text()], "true,POST,,q");
same("not UTF-8", await new Response(new Uint8Array([0xef, 0xbb, 0xbf, 65, 0xff, 0xe2, 0x82, 66])).text(), "A\ufffd\ufffdB");

// Response init.
const init = (i: any, body?: any) => {
  try {
    const x = new Response(body, i);
    return x.status + x.statusText;
  } catch (e: any) {
    return e.name;
  }
};
same("init", [init({}), init({ status: "404", statusText: "Nope" }), init({ status: 199 }), init({ status: 204 }, "x"), init({ statusText: "\n" })], "200,404Nope,RangeError,TypeError,TypeError");

// Members are on the prototypes, and check what they are called on.
const instances: [any, any, string][] = [
  [Request, new Request("http://x.test/"), "clone,text,json,url,headers"],
  [Response, new Response("x"), "clone,text,json,status,headers"],
  [Blob, new Blob(["x"]), "size,type,text,slice,stream"],
  [FormData, new FormData(), "append,get,entries,forEach"],
  [URLSearchParams, new URLSearchParams("a=1"), "append,get,entries,size,toString"],
];
for (const [C, x, members] of instances) {
  same(C.name + " own", Reflect.ownKeys(x).length, 0);
  same(C.name + " tag", Object.prototype.toString.call(x), `[object ${C.name}]`);
  for (const m of members.split(",")) {
    const d = Object.getOwnPropertyDescriptor(C.prototype, m)!;
    same(C.name + "." + m, !!d && d.enumerable && d.configurable, true);
    if (m === "text" || m === "json") {
      same(C.name + "." + m + " this", await rejection(d.value.call({})), "TypeError");
    } else {
      try {
        (d.get ?? d.value).call({}, "a", "b");
        failures.push(C.name + "." + m + " takes any this");
      } catch (e: any) {
        same(C.name + "." + m + " this", e.name, "TypeError");
      }
    }
  }
  class Sub extends C {
    extra() { return "extra"; }
  }
  const sub: any = new Sub(C === Request ? "http://x.test/" : undefined);
  same(C.name + " subclass", [sub instanceof C, sub.extra()], "true,extra");
}

// Iterating sees changes; [Symbol.iterator] is entries.
const p = new URLSearchParams("a=1");
const seen: string[] = [];
for (const [k, v] of p) {
  seen.push(k + v);
  if (k === "a") p.append("b", "2");
}
same("live", seen, "a1,b2");
same("iterator", FormData.prototype[Symbol.iterator] === FormData.prototype.entries, true);
same("params", [new URLSearchParams(new Map([["m", "1"]]) as any), new URLSearchParams(p), new URLSearchParams([["\ud800", "x"]])].join(), "m=1,a=1&b=2,%EF%BF%BD=x");

// set keeps the place of the first entry.
const f = new FormData();
for (const [k, v] of [["a", "1"], ["b", "2"], ["a", "3"]]) f.append(k, v);
f.set("a", "9");
same("set", [...f].join("|"), "a,9|b,2");

same("blob parts", await new Blob(new Set(["a", new Blob(["b"]), new Uint8Array([99])]) as any).text(), "abc");
same("slice", await new Blob(["0123456789"]).slice(-4, -1).text(), "678");
same("bytes", await new Blob(["ab"]).bytes(), "97,98");

failures.length ? failures.join("\n") : "ok";
