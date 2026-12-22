// expect: hi,1,2
// A class whose base expression is any inherits an any-typed index signature,
// instance and static, so members it does not declare are any. One extending
// a class with an index signature inherits that signature.
const lib: any = {
  B: class {
    print() {
      return "hi";
    }
    static make() {
      return 1;
    }
  },
};
class C extends lib.B {}

class Bag {
  [key: string]: any;
}
class Sub extends Bag {}
const s = new Sub();
s.count = 2;

[new C().print(), C.make(), s.count].join(",");
