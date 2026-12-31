interface HasStr { toString(): string; valueOf(): Object; hasOwnProperty(k: PropertyKey): boolean } class A implements HasStr { x = 1 }
interface NumStr { toString(): number } class B implements NumStr { x = 1 }
interface Own { constructor: Function } class C implements Own { }
class P { x = 1 } const h: HasStr = new P(); const h2: { toString(): number } = new P(); const h3: Error = { name: "", message: "" };
