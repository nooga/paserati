interface Box<A> { v: A }
interface Rec<A> { v: A; m<B>(): Rec<B> }
interface Rec2<A> { v: A; m(): Rec2<A> }
declare const a1: <U>() => Box<U>; const a2: <B>() => Box<B> = a1;
declare const b1: <U>() => Rec<U>; const b2: <B>() => Rec<B> = b1;
declare const c1: <U>() => Rec2<U>; const c2: <B>() => Rec2<B> = c1;
function f<X, Y extends X>(r: Rec<X>, s: Rec<Y>) { const q: Rec<X> = s; const t: Rec<Y> = r; }
declare const s1: <A, B>(a: A, b: B) => Rec<A>; const s2: <B, A>(a: B, b: A) => Rec<B> = s1; const s3: <X, Y>(a: X, b: Y) => Rec<Y> = s1;
declare const k1: <U extends string>() => Rec<U>; const k2: <B extends number>() => Rec<B> = k1; const k3: <B>() => Rec<B> = k1;
declare const k4: <U>() => Rec<U>; const k5: <B extends number>() => Rec<B> = k4;
export {};
