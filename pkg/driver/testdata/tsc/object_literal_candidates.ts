declare function p2<T>(a: T, b: T): T[];
declare function p3<K, V>(...e: [K, V][]): [K, V];
const a1: never = p2({ k: 1 }, { k: "x" });
const a2: never = p2({ k: 1 }, { k: 2, j: 1 });
const a3: never = p2([], ["x"]);
const a5: never = p3(["a", { k: 1 }], ["b", { k: "x" }]);
const a6: never = p3(["a", []], ["b", ["x"]]);
const a8: never = p3(["a", (x: number) => x], ["b", (x: number) => "x"]);
class C<T> { constructor(a: T, b: T) {} }
new C(1, "x"); new C({ k: 1 }, { k: "x" });
declare class D { constructor(a: string); constructor(a: number, b: number); constructor(a: number, b: string) }
new D(true); new D(1, true); new D();
