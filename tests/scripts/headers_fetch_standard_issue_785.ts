// expect: ok
// Headers follows the Fetch standard (#785). The expected values are Node's.

const failures: string[] = [];
function check(name: string, got: unknown, want: unknown) {
  const g = JSON.stringify(got), w = JSON.stringify(want);
  if (g !== w) failures.push(`${name}: got ${g}, want ${w}`);
}
function thrown(f: () => unknown): string {
  try { f(); return "nothing"; } catch (e: any) { return e.name; }
}

const h = new Headers();
h.append("set-cookie", "a=1");
h.append("Set-Cookie", "c=3");
h.append("X-B", "2");
check("entries", [...h], [["set-cookie", "a=1"], ["set-cookie", "c=3"], ["x-b", "2"]]);
check("keys", [...h.keys()], ["set-cookie", "set-cookie", "x-b"]);
check("values", [...h.values()], ["a=1", "c=3", "2"]);

const cookie: string | null = h.get("set-cookie");
check("combined get", cookie, "a=1, c=3");
check("missing", h.get("nope"), null);
const cookies: string[] = h.getSetCookie();
check("getSetCookie", cookies, ["a=1", "c=3"]);
check("no cookies", new Headers().getSetCookie(), []);

check("instance", [h instanceof Headers, typeof Headers.prototype.get, Object.keys(h).length], [true, "function", 0]);
check("tags", [String(h), String(h.entries())], ["[object Headers]", "[object Headers Iterator]"]);
class Mine extends Headers {
  first(): string { return [...this.keys()][0]; }
}
const mine = new Mine({ B: "1", A: "2" });
check("subclass", [mine.first(), mine instanceof Mine, mine instanceof Headers], ["a", true, true]);

// Init: pairs, any iterable, a record, another Headers.
check("pairs", [...new Headers([["set-cookie", "a=1"], ["b", "2"]])], [["b", "2"], ["set-cookie", "a=1"]]);
check("map", [...new Headers(new Map([["b", "1"], ["A", "2"]]) as any)], [["a", "2"], ["b", "1"]]);
check("record", [...new Headers({ B: "1", b: "2", a: "" })], [["a", ""], ["b", "1, 2"]]);
const copy = new Headers(h);
copy.set("x-b", "3");
check("copy", [h.get("x-b"), copy.get("X-B"), copy.getSetCookie().length], ["2", "3", 2]);
check("bad init", [null, "x", 5, [["a"]], [1]].map((i) => thrown(() => new Headers(i as any))), Array(5).fill("TypeError"));

// Changes.
h.set("SET-COOKIE", "z=9");
check("set replaces", h.getSetCookie(), ["z=9"]);
h.delete("Set-Cookie");
check("delete", [h.has("set-cookie"), new Headers({ e: "" }).has("E")], [false, true]);
h.set("t", " \t a b \r\n");
check("trimmed", h.get("t"), "a b");

const invalid: (() => unknown)[] = [
  () => h.append("a b", "1"), () => h.get(""), () => h.set("a", "x\ny"), () => h.set("a", "\u0100"),
  () => (h as any).append("a"), () => (h as any).forEach(1), () => Headers.prototype.get.call({} as any, "a"),
  () => (Headers as any)(), () => Response.error().headers.append("a", "1"),
];
check("errors", invalid.map(thrown), invalid.map(() => "TypeError"));

// Iteration sees changes made on the way.
const live = new Headers({ a: "1", c: "1" });
const seen: string[] = [];
for (const [name] of live) {
  seen.push(name);
  if (name === "a") live.set("b", "1");
}
check("live", seen, ["a", "b", "c"]);

const calls: unknown[] = [];
new Headers({ a: "1" }).forEach(function (this: any, value, name, all) {
  calls.push(value, name, all instanceof Headers, this.z);
}, { z: 9 });
check("forEach", calls, ["1", "a", true, 9]);
check("forEach error", thrown(() => live.forEach(() => { throw new RangeError(); })), "RangeError");

check("response", [...new Response(null, { headers: [["Q", "1"]] }).headers], [["q", "1"]]);
check("request", new Request("http://x/", { headers: { Q: "1" } }).headers.get("q"), "1");
check("json", [...Response.json({}, {}).headers], [["content-type", "application/json"]]);

failures.length === 0 ? "ok" : failures.join("; ");
