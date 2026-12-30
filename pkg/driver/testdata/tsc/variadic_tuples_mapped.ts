// Mapped and recursive conditional types spread into tuples.
interface Some { _o: unknown }
type Out<T> = T extends { _o: any } ? T["_o"] : unknown;
type M<T extends readonly Some[]> = { [k in keyof T]: Out<T[k]> };
type M2<T extends readonly Some[], R> = [...M<T>, ...(R extends Some ? Out<R>[] : [])];
type WithOpt<T extends readonly Some[]> = T extends readonly [...infer Prefix extends Some[], infer Tail extends Some] ? Tail["_o"] extends undefined ? [...WithOpt<Prefix>, Out<Tail>?] : { [k in keyof T]: Out<T[k]> } : [];
type WO<T extends readonly Some[], R extends Some | null> = [...WithOpt<T>, ...(R extends Some ? Out<R>[] : [])];
type S = { _o: string }; type N = { _o: number }; type U = { _o: undefined };
declare const a: M<[S, N]>; const a1: [string, number] = a;
declare const b: M2<[S, N], null>; const b1: [string, number] = b;
declare const c: M2<[S, N], S>; const c1: [string, number, ...string[]] = c;
declare const d: WithOpt<[S, N]>; const d1: [string, number] = d;
declare const e: WO<[S, N], null>; const e1: [string, number] = e;
declare const f: WO<[S, U], null>; const f1: [string, undefined?] = f;
const g1: [number, number] = e; // error
const g2: [string] = e; // error
