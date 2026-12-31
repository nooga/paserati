// x!, x?. and guards on a T[K].
interface I { a: number; b?: string; c: { x: number } | null }
function f<K extends keyof I, T, L extends keyof T>(i: I, k: K, t: T, l: L, v: T[L]) {
  i[k]!.toString(); const x = i[k]!; x.toString(); const y: I[K] = i[k]!; t[l]!.toString(); const z = v!; z.toString(); const w: T[L] = v!; const q: null = i[k]!; const r: null = v!;
  (i[k] as string).length; (v as any).foo; (v as unknown as string).length; const s = i[k] ?? "d"; const u = v ?? 1; const p = v || 1; const o = v && 1; if (!v) return; v.toString(); return v;
}
