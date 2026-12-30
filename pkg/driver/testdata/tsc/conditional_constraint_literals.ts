// A literal argument stays one when the parameter's constraint is a
// conditional type with a primitive branch.
type Keys<O, K extends keyof O> = Extract<O[K] extends object ? keyof O[K] : never, string>;
type Foo = { a: { "1": 123; "2": string } };
declare class Bar<O extends { [k: string]: object }> {
  set<K1 extends keyof O, K2 extends Keys<O, K1>, V extends O[K1][K2]>(k1: K1, k2: K2, v: V): V;
}
declare const bar: Bar<Foo>;
bar.set("a", "1", 123);
bar.set("a", "2", "x");
bar.set("a", "1", true);
bar.set("a", "3", 123);
bar.set("a", "2", 5);
