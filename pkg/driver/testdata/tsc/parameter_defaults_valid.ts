function pad(s: string, n = 2, ch = " ") { return ch.repeat(n) + s; }
const a: string = pad("x"); pad("x", 3, "-");
function opts({ a = 1, b = "q" } = {}, list = [] as string[], cb = (x: number) => x + 1) { return [a.toFixed(), b.trim(), list.length, cb(1)]; }
opts(); opts({ a: 2 }, ["z"], x => x * 2);
class P { constructor(public x = 0, private tag = "t") {} move(dx = 1, dy?: number) { this.x += dx; return this.tag + (dy ?? 0); } }
new P().move(); new P(1, "q").move(2, 3);
const k = (flag = false, v = null as string | null) => flag ? v : "n"; k(true, "s");
function later(a = 1, b = a + 1, c = [a, b]) { return c.map(n => n.toFixed()); } later(1, 2);
const handlers = { on(name = "x", fn = () => {}) { fn(); return name.length; } }; handlers.on("y", () => 3);
for (const [n, v] of Object.entries({ a: 1, b: 2 })) { n.trim(); v.toFixed(); }
const sum = Object.values({ a: 1 }).reduce((p, c) => p + c, 0); const mm = new Map(Object.entries({ a: 1 })); mm.get("a")?.toFixed(); new Map([["k", { z: 1 }]]).forEach((v, k) => v.z + k.length);
