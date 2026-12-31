// set and add return the collection they are called on.
export {};
const m: Map<string, number> = new Map();
m.set("a", 1).set("b", 2).get("a")!.toFixed();
m.set("a", 1).set("b", 2).get("a")!.nope;
m.set("a", 1).set("b", "2");
const s = new Set<number>();
s.add(1).add(2).forEach(v => v.nope);
s.add(1).add("2");
const w: WeakMap<object, number> = new WeakMap();
w.set({}, 1).get({})!.nope;

type F = (...a: any[]) => void;
const emitter: { h: Map<string, Set<F>>; on(e: string, f: F): void } = {
    h: new Map(),
    on(e, f) {
        (this.h.get(e) ?? this.h.set(e, new Set()).get(e)!).add(f);
        this.h.set(e, new Set()).get(e)!.nope;
    },
};
class Q {
    h: Map<string, number> = new Map();
    m() { return this.h.set("", 1).get("")!; }
}
new Q().m().nope;
