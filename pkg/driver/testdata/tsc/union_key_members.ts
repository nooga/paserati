// Optional, private and missing members, characters of a string, reached by a union key.
declare const u: { k: "a"; v: number } | { k: "b"; v: string; w: boolean }; declare const uk: "k" | "v"; declare const uw: "k" | "w"; const e: null = u[uk]; const f: null = u[uw]; const g: null = u["w"];
declare const s: string; const o: null = s[0]; const p: null = s["length"]; declare const sk: "length" | "trim"; const r: null = s[sk];
interface Opt { a?: number; b?: string } declare const op: Opt; declare const ok: keyof Opt; const x: null = op[ok]; op[ok] = undefined; op[ok] = 1; op[ok]!.toString(); op[ok].toString(); op?.[ok]?.toString();
declare let mu: Opt | undefined; mu[ok]; mu?.[ok]; const y: null = mu?.[ok]; declare const ro: { readonly a: number; b: number }; declare const rk: "a" | "b"; ro[rk] = 1; ro[rk]++; delete op[ok]; delete ro[rk];
