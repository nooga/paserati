declare const e: [string, number][]; declare const o: { s: [string, number][] } | undefined;
const a: [string, string][] | undefined = e.map(([n, c]) => [n, n]);
const b: [string, string][] = e?.map(([n, c]) => [n, n]);
const c: [string, string][] = o!.s.map(([n, c]) => [n, n]);
const d: [string, string][] | undefined = o?.s.map(([n, c]) => [n, n]);
declare function v(x?: [string, string][]): void; v(e.map(([n, c]) => [n, n])); v(o?.s.map(([n, c]) => [n, n]));
const f: [string, string][] = o?.s.map(([n, c]) => [n, n]) ?? [];
