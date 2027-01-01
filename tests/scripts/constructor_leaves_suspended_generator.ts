// A constructor whose frame reuses the slot a suspended generator last ran in
// must not end that generator when it returns.
class Base { x: number; constructor(...a: number[]) { this.x = 1; } }
class Derived extends Base { y: number; constructor(...a: number[]) { super(...a); this.y = 2; } }

const log: string[] = [];
function* gen(name: string) {
  try { yield 1; yield 2; yield 3; } finally { log.push(name + " finally"); }
}
const one = [1];
const makers: [string, () => void][] = [
  ["class", () => { new Base(); }],
  ["derived", () => { new Derived(); }],
  ["spread", () => { new Base(...one); }],
  ["derived spread", () => { new Derived(...one); }],
];
for (const [name, make] of makers) {
  const it = gen(name);
  it.next();
  new Base();
  new Derived();
  new Base(...one);
  new Derived(...one);
  make();
  one.forEach(() => make());
  const r = it.next();
  log.push(name + " " + r.value + " " + r.done);
  it.return(undefined);
}
log.join("; ");
// expect: class 2 false; class finally; derived 2 false; derived finally; spread 2 false; spread finally; derived spread 2 false; derived spread finally
