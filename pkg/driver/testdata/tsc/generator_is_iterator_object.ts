class V { private v: number[] = []; *values() { yield* this.v; } *w() { yield 1 } }
const a: MapIterator<number> = new V().values(); const b: MapIterator<number> = new V().w();
declare const g: Generator<number, void, unknown>; const c: MapIterator<number> = g; const d: IterableIterator<number> = g; const e: IteratorObject<number, any> = g;
g.map(x => x.nope); for (const x of g.filter(x => x > 1)) { x.trim(); } const h: string = g.take(2).toArray();
function* gg() { const r: string = yield 1; return 2; } const it: Iterable<number> = gg(); const it2: Generator<number, number, string> = gg(); const it3: Generator<string> = gg();
class T { m(): number; n(): string } new T().m().trim();
export {};
