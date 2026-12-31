interface L1<E> { on<K extends keyof E>(k: K): void }
interface L2<E> { on<K extends keyof E>(k: K, e: E[K]): void }
interface L3<E> { on<K extends keyof E>(k: K, f: (e: E[K]) => void): void }
interface L4<E> { on<K extends keyof E>(k: K, f: () => E[K]): void }
interface L5<E> { on<K extends keyof E>(k: K): E[K] }
interface L6<E> { on: <K extends keyof E>(k: K, f: (e: E[K]) => void) => void }
function f1<E>(a: { on<K extends keyof E>(k: K): void }) { const l: L1<E> = a; }
function f2<E>(a: { on<K extends keyof E>(k: K, e: E[K]): void }) { const l: L2<E> = a; }
function f3<E>(a: { on<K extends keyof E>(k: K, f: (e: E[K]) => void): void }) { const l: L3<E> = a; }
function f4<E>(a: { on<K extends keyof E>(k: K, f: () => E[K]): void }) { const l: L4<E> = a; }
function f5<E>(a: { on<K extends keyof E>(k: K): E[K] }) { const l: L5<E> = a; }
function f6<E>(a: { on<K extends keyof E>(k: K, f: (e: E[K]) => void): void }) { const l: L6<E> = a; }
function f7<Q>(a: { on<K extends keyof Q>(k: K): Q[K] }, b: { on<K extends keyof Q>(k: K, f: (e: Q[K]) => void): void }) { const l: L5<Q> = a; const m: L3<Q> = b; }
function f8<E>(a: L3<E>, b: L5<E>) { const m: { on<K extends keyof E>(k: K, f: (e: E[K]) => void): void } = a; const l: { on<K extends keyof E>(k: K): E[K] } = b; }
type M = { a: 1; b: 2 }; interface LM { on<K extends keyof M>(k: K, f: (e: M[K]) => void): void }
declare const lm: LM; const lg: L3<M> = lm; declare const lh: L3<M>; const li: LM = lh; const lj: L3<{ a: 1; c: 3 }> = lm;
