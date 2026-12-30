// Conditional types over typeof a const, used before and after it.
interface ZT<O> { _zod: { output: O } } 
type Infer<T> = T extends { _zod: { output: any } } ? T["_zod"]["output"] : unknown;
declare function mk<O>(o: O): ZT<O>;
const A = mk({ id: 1 }); type A = Infer<typeof A>;
const a1: A = { id: 1 }; const a2: A = { id: "1" }; // error
function f(x: A) { const n: string = x.id; } // error
f({ id: "2" }); // error
f({ id: 2, q: 1 }); // error
type KA = keyof A; const k: KA = "id"; const k2: KA = "zz"; // error
type B = Infer<typeof B>; const B = mk({ b: "s" }); const b1: B = { b: 1 }; // error
function g(x: Infer<typeof A>): Infer<typeof B> { return { b: x.id }; } // error
interface H { a: A; bs: B[] } const h: H = { a: { id: 1 }, bs: [{ b: 2 }] }; // error
class K { m(x: A): B { return { b: x.id }; } } // error
