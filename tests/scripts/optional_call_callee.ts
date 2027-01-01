// An optional call, and a call of a parenthesized chain, is made on the object
// its function was read from, however the chain before it is written.
// expect: f f12 f f o | f f r f f 1 | f f o TypeError | p p sub sub! | U U U 0 | f3! 2000 x
class P { #p() { return "p"; } priv() { return this?.#p?.(); } deep() { return this.self?.self.#p?.(); } get self() { return this; } name() { return this.v; } v = "base"; }
class Q extends P { v = "sub"; viaSuper() { return super.name?.(); } viaKey() { return super["name"]?.() + "!"; } }
const q = new Q();
const o: any = {
  id: "o", nul: null,
  me(...a: any[]) { return this && this.id + a.join(""); },
  f: { id: "f", me(...a: any[]) { return this && this.id + a.join(""); }, r() { return { id: "r", me() { return this && this.id; } }; } },
  mk() { return this.f; },
};
let u: any, side = 0;
const s = () => { side++; return "me"; };
const name = (f: () => any) => { try { return String(f() ?? "U"); } catch (e: any) { return e.name; } };
function last() { return o?.f.me?.(3) + "!"; }
function down(n: number, acc = 0): number { return n ? down?.(n - 1, acc + 1) : acc; }
function read() { return o.mk()?.id && { x: "x" }?.x; }
[
  [() => o?.f.me?.(), () => o?.f.me?.(...[1, 2]), () => o?.f["me"]?.(), () => o?.["f"].me?.(), () => o?.["me"]?.()],
  [() => o.mk?.().me?.(), () => o["mk"]?.().id, () => o?.mk().r().me?.(), () => o?.mk?.()["me"]?.(), () => o?.f.me.call?.(o.f), () => o["mk"]?.()["id"].length],
  [() => (o?.f.me)(), () => (o?.f.me)?.(), () => (o?.["me"])(...[]), () => (u?.f.me)()],
  [() => q.priv(), () => q.deep(), () => q.viaSuper(), () => q.viaKey()],
  [() => o?.f.nope?.().a.b, () => u?.[s()].me?.(s()), () => o.nul?.b.c?.(s()), () => side],
  [last, () => down(2000), read],
].map(row => row.map(name).join(" ")).join(" | ");
