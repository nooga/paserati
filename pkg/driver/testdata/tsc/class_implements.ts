interface Cmp<T> { compare(other: T): number; label?: T }
namespace N { export interface U { name: string } export interface G<T> { v: T; next?: G<T> } export class K { k = "" } }
class A1 implements Cmp<A1> { compare(o: A1) { return 1 } }
class A2 implements Cmp<string> { compare(o: number) { return 1 } }
class A3 implements Cmp<string> { }
class A4 implements Cmp<string> { compare(o: string) { return 1 } label = 1 }
class B1 implements N.U { name = "x" }
class B2 implements N.U { name = 1 }
class B3 implements N.U { }
class C1<T> implements N.G<T> { constructor(public v: T) {} }
class C2<T> implements N.G<T> { constructor(public v: T[]) {} }
class C3<T> implements N.G<T[]> { constructor(public v: T[]) {} next?: C3<T> }
class D1 implements N.K { k = 1 }
class D2 implements N.K { }
class E1 implements Iterable<number> { *[Symbol.iterator]() { yield 1 } }
class E2 implements Iterable<number> { }
class E3 implements PromiseLike<number> { then<A = number, B = never>(f?: ((v: number) => A | PromiseLike<A>) | null, r?: ((e: any) => B | PromiseLike<B>) | null): Promise<A | B> { return null as any } }
class E4 implements AsyncIterable<number> { async *[Symbol.asyncIterator]() { yield 1 } }
class E5 implements Iterator<number> { next(): IteratorResult<number> { return { done: true, value: undefined } } }
type U1 = { a: 1 } | { a: 2 }; type P<T> = Partial<Record<"a" | "b", T>>; type I2 = Cmp<string> & N.U;
class F1 implements U1 { a = 1 as const }
class F2 implements P<number> { a = 1 }
class F3 implements P<number> { a = "x" }
class F4 implements I2 { name = "x"; compare(o: string) { return 1 } }
class F5 implements I2 { name = "x" }
class F6<T> implements T { }
class F7 implements Missing { }
class F8 implements Missing<string>, N.Missing { }
class G1 implements Pick<N.U, "name"> { }
class G2 implements Cmp<Undefd> { compare() { return 1 } }
const H = class implements Cmp<number> { };
class J1 implements Omit<Map<string, number>, "size"> { }
interface Fn { (a: number): string; p: number } class J2 implements Fn { p = 1 }
interface Ix { [k: string]: number } class J3 implements Ix { a = 1 }
abstract class J4 implements Cmp<string> { abstract compare(o: string): number }
abstract class J5 implements Cmp<string> { }
class J6 implements Array<number> { }
class J7 implements ReadonlyArray<number>, Date { }
class Base2 { compare(o: string) { return 1 } } class J8 extends Base2 implements Cmp<string> { }
class J9 extends Base2 implements Cmp<number> { }
class Pv { private x = 1; y = 2 } class J10 implements Pv { y = 2 }
