// {} disappears from an intersection with an object type.
type A = { id: number; name: string } & {};
const a: A = { id: 1 }; // TS2741
const b: A = { id: 1, name: "x", q: 1 }; // TS2353
type B = { id: number } & { name: string; z: number };
const c: B = { id: 1 }; const d: B = {}; 
type M<T> = { [K in keyof T]: T[K] };
const e: M<A> = { id: 1 }; const f: M<B> = { id: 1 }; const g: M<A> & {} = { id: 1 };
declare const v: { id: number }; const h: A = v; const i: M<B> & {} = v; const j: M<A> = v;
const k: { a: string } | (A) = { id: 1 };
function p(x: A) {} p({ id: 1 }); p(v);
