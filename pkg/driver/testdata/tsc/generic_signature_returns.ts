interface IOption<A> { get(): A; flatten<B>(): IOption<B> }
class None<T> { get(): T { throw null; } flatten<U>(): IOption<U> { throw null } }
interface None2<T> { get(): T; flatten<U>(): IOption<U> }
declare const n: None<string>; const o1: IOption<string> = n; const o2: IOption<number> = n;
declare const n2: None2<string>; const o3: IOption<string> = n2; const o4: IOption<number> = n2;
function f<X>(a: None<X>, b: None2<X>) { const c: IOption<X> = a; const d: IOption<X> = b; const e: IOption<string> = a; }
declare const g1: <U>() => IOption<U>; const g2: <B>() => IOption<B> = g1;
declare const h1: { m<U>(): IOption<U> }; const h2: { m<B>(): IOption<B> } = h1;
interface L<A> { map<B>(f: (t: A) => B): L<B> }
declare const m1: { map<D>(f: (t: string) => D): L<D> }; const m2: L<string> = m1; const m3: L<number> = m1;
export {};
