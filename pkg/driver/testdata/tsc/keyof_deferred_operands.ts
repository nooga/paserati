// keyof a type that is still being worked out.
type User = { name: string; tags: string[] };
type K = keyof User; const k1: K = "tags"; const k2: K = "zip"; // error
type Inf<T> = T extends { o: any } ? T["o"] : unknown;
interface S<O> { o: { [K in keyof O]: O[K] } & {} }
declare function mk<T>(t: T): S<T>;
const X = mk({ name: "", tags: [""] });
type KX = keyof Inf<typeof X>; const l1: KX = "tags"; const l2: KX = "zip"; // error
type KY = keyof (typeof X)["o"]; const m1: KY = "tags"; const m2: KY = "zip"; // error
