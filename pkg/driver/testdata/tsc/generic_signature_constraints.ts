interface Rec<A> { v: A; m<B>(): Rec<B> }
declare const k1: <U extends string>() => Rec<U>; const k3: <B>() => Rec<B> = k1; const k2: <B extends number>() => Rec<B> = k1;
declare const j1: <U extends string>(u: U) => Rec<U>; const j3: <B>(u: B) => Rec<B> = j1; 
