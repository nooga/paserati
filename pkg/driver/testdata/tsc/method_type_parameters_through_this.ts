// Methods with type parameters of an interface instance keep them, and bind `this`.
type Out<T> = T extends { _o: any } ? T["_o"] : unknown;
interface Sch<O = unknown> { _o: O; pipe<T extends Sch<any>>(target: T): Pipe<this, T>; pp<T extends Sch>(target: T): P2<this, T> }
interface Pipe<A extends Sch, B extends Sch> extends Sch<Out<B>> { a: A; b: B }
interface P2<A extends Sch, B extends Sch> { a: A; b: B; o: Out<B>; oa: Out<A> }
interface Num extends Sch<number> { n: 1 }
interface Str extends Sch<string> { s: 1 }
declare const s: Str; declare const n: Num;
const p1: number = s.pipe(n)._o;
const p2: string = s.pipe(n)._o; // error
const p3: string = s.pp(n).o; // error
const p4: number = s.pp(n).oa; // error
const p5: string = s.pipe(n).b; // error
const p6: string = s.pipe(n).pipe(s).a.b._o; // error
declare const pp: Pipe<Str, Num>;
const p7: string = pp._o; // error
