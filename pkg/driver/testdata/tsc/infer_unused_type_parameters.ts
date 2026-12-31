// `infer` of type parameters that no member mentions.
interface Tag<A> {
}
type Un<T> = T extends Tag<infer X> ? X : 0;
const a: null = null! as Un<Tag<string>>;
class Repo<E, K = string> {
	private e?: E;
}
type EntityOf<R> = R extends Repo<infer E, any> ? E : never;
const b: null = null! as EntityOf<Repo<{
	id: 1;
}>>;
class Sub extends Repo<number> {
}
const c: null = null! as EntityOf<Sub>;
