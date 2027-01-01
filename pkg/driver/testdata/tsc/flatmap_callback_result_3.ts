type Cell = string | number | null; declare const US: string[]; declare const on: { [k: string]: number[] }; declare function line(n: number): Cell[]; declare const gone: { id: number; u: string }[];
const s1 = US.flatMap((u) => { return on[u].flatMap((id) => { if (id > 1) return []; return [line(id)]; }); }); const q1: null = s1;
const s2 = on.a.flatMap((id) => { if (id > 1) return []; return [line(id)]; }); const q2: null = s2;
declare function table(a: string, rows: Cell[][]): void; table("a", gone.flatMap((q) => { if (q.id > 1) return []; return [[q.id, q.u, q.id + 1]]; }));
table("a", gone.flatMap((q) => (q.id > 1 ? [] : [[q.id, q.u, q.id + 1]]))); const s3: Cell[][] = on.a.flatMap((id) => { if (id > 1) return []; return [line(id)]; });
let u1: number[] | string[] = []; u1 = []; u1.push; const u2: { a: number[] | readonly string[] } = { a: [] }; u2.a = []; const u3: number[] | [] = []; const u4: [] | [number] = []; function u5(x: number[] | string[] = []) { return x; }
