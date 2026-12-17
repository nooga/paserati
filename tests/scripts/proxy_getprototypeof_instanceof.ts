// expect: true,true,true,true,false
// paserati#762: instanceof walks the prototype chain with [[GetPrototypeOf]],
// so a Proxy's getPrototypeOf trap is consulted, also for a Proxy further up
// the chain.
class A {}
const p: any = new Proxy({}, {
  getPrototypeOf() {
    return A.prototype;
  },
});
const r: boolean[] = [];
r.push(p instanceof A);
r.push(Object.getPrototypeOf(p) === A.prototype);
r.push(A.prototype.isPrototypeOf(p));
r.push(Object.create(p) instanceof A);
r.push(({}) instanceof A);
r.join(",");
