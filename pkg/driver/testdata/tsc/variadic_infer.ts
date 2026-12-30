// infer patterns with a rest before the last element.
type S = { _o: string }; type U = { _o: undefined };
type P1<T extends readonly unknown[]> = T extends readonly [...infer P extends unknown[], infer L] ? [P, L] : 0;
const a: P1<[S, U]> = 0; const b: P1<[S]> = 0;
type W<T extends readonly S[]> = T extends readonly [...infer P extends S[], infer L extends S] ? [...W<P>, L?] : [];
const c: W<[S]> = 0; const d: W<[S, S]> = 0;
type W2<T extends readonly unknown[]> = T extends readonly [...infer P, infer L] ? [...W2<P>, L?] : [];
const e: W2<[S]> = 0; const f: W2<[S, S]> = 0;
type V<T extends readonly unknown[]> = T extends readonly [...infer P, infer L] ? L extends string ? [...V<P>, L?] : { [k in keyof T]: T[k] } : [];
const g: V<[1, "a"]> = 0; const h: V<["b", "a"]> = 0; const i: V<[1]> = 0;
type V2<T extends readonly unknown[]> = T extends readonly [...infer P, infer L] ? L extends string ? [...V2<P>, L?] : T : [];
const j: V2<[1, "a"]> = 0;
type V3<T extends readonly unknown[]> = T extends readonly [...infer P, infer L] ? L extends string ? V3<P> : T : [];
const k: V3<[1, "a"]> = 0;
