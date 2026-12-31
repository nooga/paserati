// Schemas that contain themselves through getters, with zod's output types.
type OptionalOut = { _zod: { optout: "optional" } };
type Shape = Record<string, any>;
type Prettify<T> = { [K in keyof T]: T[K] } & {};
type ObjectOutput<S extends Shape> = Prettify<
    { -readonly [k in keyof S as S[k] extends OptionalOut ? never : k]: S[k]["_zod"]["output"] } &
    { -readonly [k in keyof S as S[k] extends OptionalOut ? k : never]?: S[k]["_zod"]["output"] }>;
type output<T> = T extends { _zod: { output: any } } ? T["_zod"]["output"] : unknown;

interface Base { optout?: "optional" | undefined }
interface Internals<O> extends Base { output: O }
interface Some { _zod: Base }
interface Type<I extends Base = Internals<any>> {
    _zod: I;
    parse(x: unknown): output<this>;
    optional(): Optional<this>;
    nullable(): Nullable<this>;
}
interface OptionalInternals<T extends Some> extends Base { output: output<T> | undefined; optout: "optional" }
interface Optional<T extends Some> extends Type<OptionalInternals<T>> { unwrap(): T }
interface NullableInternals<T extends Some> extends Base { output: output<T> | null; optout: T["_zod"]["optout"] }
interface Nullable<T extends Some> extends Type<NullableInternals<T>> { unwrap(): T }
interface ArrayInternals<T extends Some> extends Base { output: output<T>[] }
interface List<T extends Some> extends Type<ArrayInternals<T>> { element: T }
interface ObjectInternals<S extends Shape> extends Base { output: ObjectOutput<S> }
interface Obj<S extends Shape> extends Type<ObjectInternals<S>> { shape: S }
declare const z: {
    object<S extends Shape>(shape: S): Obj<S>;
    array<T extends Some>(element: T): List<T>;
    string(): Type<Internals<string>>;
    number(): Type<Internals<number>>;
};

// itself, optional
const Node1 = z.object({ v: z.number(), get next() { return Node1.optional(); } });
type Node1 = output<typeof Node1>;
const a1: Node1 = { v: 1, next: { v: 2, next: { v: 3 } } };
const a2: Node1 = { v: 1, next: { v: "2" } };
const a3: Node1 = { v: 1, next: { v: 2, next: { v: "x" } } };
Node1.parse({}).next.v;
Node1.shape.next.unwrap().shape.next.nope;

// an array of itself
const Cat = z.object({ name: z.string(), get subs() { return z.array(Cat); } });
type Cat = output<typeof Cat>;
const b1: Cat = { name: "a", subs: [{ name: "b", subs: [] }] };
const b2: Cat = { name: "a", subs: [{ name: 1, subs: [] }] };
const b3: Cat = { name: "a", subs: [{ name: "b" }] };
Cat.parse({}).subs[0].subs[0].name.nope;

// two that contain each other
const User = z.object({ email: z.string(), get posts() { return z.array(Post); } });
const Post = z.object({ title: z.string(), get author() { return User; } });
type User = output<typeof User>;
type Post = output<typeof Post>;
const u1: User = { email: "", posts: [{ title: "", author: { email: "", posts: [] } }] };
const u2: User = { email: "", posts: [{ title: 1, author: { email: "", posts: [] } }] };
const p1: Post = { title: "", author: { email: 1, posts: [] } };

// several getters: neither may be judged without the other
const Tree = z.object({
    get left() { return Tree.optional(); },
    get right() { return Tree.nullable(); },
    v: z.number(),
});
type Tree = output<typeof Tree>;
const t1: Tree = { v: 1, right: null, left: { v: 2, right: { v: 3, right: null } } };
const t2: Tree = { v: 1, right: null, left: { v: 2, right: { v: "3", right: null } } };
const t3: Tree = { v: 1, right: 1 };
const t4: Tree = { v: 1 };

// inside another object, and with a return annotation
const Deep = z.object({ get d() { return z.array(z.object({ x: Deep })); } });
const d1: output<typeof Deep> = { d: [{ x: { d: [] } }] };
const d2: output<typeof Deep> = { d: [{ x: { d: 1 } }] };
const Cat2 = z.object({ name: z.string(), get subs(): List<typeof Cat2> { return z.array(Cat2); } });
const e1: output<typeof Cat2> = { name: "a", subs: [{ name: 1, subs: [] }] };
