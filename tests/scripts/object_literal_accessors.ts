// A getter gives a property its result's type; one without a setter is
// readonly.
// expect: 3
const o = {
  n: 1,
  get double() { return 2; },
  get rw(): number { return this.n; },
  set rw(v: number) { this.n = v; },
};
const d: number = o.double;
// @ts-expect-error
const s: string = o.double;
// @ts-expect-error
if (false) o.double = 3;
o.rw = 3;
// @ts-expect-error
o.rw = "3";
o.n;
