type V = [number, number]; declare const nn: number[][]; declare const built: { l?: V[] }[];
const a1 = [1, 2].flatMap((d) => [3, 4].map((z) => [d, z, d + z]));
const a2: [number, number][] = [1, 2].flatMap((z) => (z === 1 ? [] : [[z, z], [z, 2]] as [number, number][]));
const a3: [number, number][] = [1, 2].flatMap((c) => [3, 4].flatMap((d) => [5].map((z) => [c + d, z] as [number, number])));
const a4: [number, number, number][] = [1].flatMap((x) => [2].map((z, i): [number, number, number] => (i % 2 ? [x, x, z] : [x, x, z])));
const a5 = nn.flatMap(([a, b], i) => { if (i) return []; return [[a, b]]; });
const a6 = [1, 2].flatMap((id) => { if (id > 1) return []; return [["a", id, null]]; });
const a7: [number, boolean][] = [true, false].flatMap((out) => { return [1, 2].map((x) => [x, out] as [number, boolean]); });
const a8 = nn.flatMap((q) => { const out: V[][] = []; return out; });
function f9(hit: number[]) { let left: V[][] = [[[1, 2]]]; for (const b of hit) left = left.flatMap((q) => { const out: V[][] = []; return out; }); return left; }
const a10 = [1, 2].map((y) => [-1, 1].flatMap((side) => Array.from({ length: 2 }, (_, i) => [side, i, y])));
const a11: { rows: (string | number | null)[][] } = { rows: ["a"].filter((f) => f).flatMap((f) => f.split(" ").map((t, k) => [k ? "" : f, t])) };
const a12 = [...built.flatMap((m) => m.l ?? []), ...built.filter((w) => w).flatMap((w) => w.l!)];
const a13: [number, number][] = [1, 2].flatMap((z) => (z === 1 ? [] : [[z, z], [z, 2]]));
const a14 = ([["OUT", [1]], ["IN", [2]]] as const).flatMap(([way, l]) => l.map((x) => [way, x]));
const a15: number[][] = nn.flatMap((q) => [[q[0], 1]]); const a16: string[] = [1].flatMap((q) => [String(q)]); const a17: string[] = [1].flatMap((q) => String(q));
