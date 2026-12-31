// `infer` through base classes and optional members.
class Repo<E> {
	find(): E { return null!; }
}
class Users extends Repo<{
	id: string;
}> {
	extra = 1;
}
type EntityOf<R> = R extends Repo<infer E> ? E : never;
const c: null = null! as EntityOf<Users>;
interface Handler<I, O> {
	run(i: I): O;
	opt?: number;
}
interface H2 extends Handler<string, Date> {
	x: 1;
}
type In<H> = H extends Handler<infer I, any> ? I : never;
type Out<H> = H extends Handler<any, infer O> ? O : never;
const d: null = null! as In<H2>;
const e: null = null! as Out<H2>;
abstract class Cmd<A> {
	abstract args: A;
}
class Go extends Cmd<[
	number
]> {
	args: [
		number
	] = [1];
}
class Go2 extends Go {
}
type ArgsOf<C> = C extends Cmd<infer A> ? A : never;
const f: null = null! as ArgsOf<Go2>;
const g: null = null! as ArgsOf<{
	nope: 1;
}>;
class Store<S> {
	state!: S;
}
class My extends Store<{
	n: number;
}> {
}
type StateOf<T extends Store<any>> = T extends Store<infer S> ? S : never;
const s: StateOf<My> = { n: "x" };
type P = {
	a?: string;
};
type Av<T> = T extends {
	a?: infer A;
} ? A : 0;
const h: null = null! as Av<P>;
const i: null = null! as Av<{}>;
const j: null = null! as Av<{
	a: number;
}>;
class Priv<E> {
	private e?: E;
}
class PS extends Priv<number> {
}
type PE<R> = R extends Priv<infer E> ? E : never;
const k: null = null! as PE<PS>;
