// expect: number,string,boolean,number,number,string
// paserati#765: Number()/String()/Boolean() called as plain functions inside a
// constructor that runs under Reflect.construct (or in anything it calls)
// return primitives, not wrapper objects.
class C {
  a: any;
  b: any;
  c: any;
  constructor(s: string) {
    this.a = Number(s);
    this.b = String(5);
    this.c = Boolean(1);
  }
}
function helper(s: string): any {
  return Number(s);
}
function G(this: any, s: string) {
  this.a = helper(s);
  this.s = String(7);
}
const c: any = Reflect.construct(C, ["5"]);
const g: any = Reflect.construct(G as any, ["5"]);
// Still a primitive after construction, and `new` still makes wrappers.
const w: any = new (Number as any)(1);
[typeof c.a, typeof c.b, typeof c.c, typeof g.a, typeof Number("3"), typeof g.s].join(",");
