// #737: a `declare` field is type-only; it must not reset an inherited field.
class A { x: number = 1; through: number[] = []; static s: number = 5; }
class B extends A {
  declare x: number;
  declare static s: number;
  declare through: number[];
  m() { this.through = [1]; }
}
const b = new B();
JSON.stringify([b.x, Array.isArray(b.through), B.s, Object.getOwnPropertyNames(B).includes("s")]);
// expect: [1,true,5,false]
