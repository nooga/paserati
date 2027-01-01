// expect: 1,1,2,2|a:b|yes|7|k|none
// Valid everyday code whose types come from the context of a callback, an
// operand or a class's own name.
type Pair = [number, number];
const pairs: Pair[] = [1, 2].flatMap((z) => (z > 5 ? [] : [[z, z]]));

const groups = new Map<string, Set<string>>();
const group = groups.get("x") ?? new Set();
group.add("a").add("b");
const joined: string = [...group].join(":");

type Query = { disabled?: boolean; size: number };
function size(q?: Query): number {
  return !q || q.disabled ? 0 : q.size;
}

class Shape<D extends {} = {}> {
  data!: D;
  visit(cb: (s: Shape) => void): void { cb(this); }
}
class Square<D extends {} = {}> extends Shape<D> { side = 7; }
let side = 0;
const shape: Shape = new Square();
shape.visit((s) => { if (s instanceof Square) side = s.side; });

const keys = new URLSearchParams("k=1").keys().map((k) => k).toArray();
const source: { rows: [string, number][] } | undefined = undefined as any;
const named = new Map<string, string>(source?.rows.map(([n]) => [n, n]));

[pairs.flat().join(","), joined, size({ size: 1 }) ? "yes" : "no", side, keys[0], named.size || "none"].join("|");
