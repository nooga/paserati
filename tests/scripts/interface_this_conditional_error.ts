// A conditional on `this` is decided for the receiver: "yes" once the
// deriving interface has the member, "no" on the base.
// expect_compile_error: Type '"no"' is not assignable to type '"yes"'.
interface Base {
  has: this extends { extra: any } ? "yes" : "no";
  copy: { [P in keyof this]: this[P] };
}
interface Der extends Base {
  extra: string;
}
declare const b: Base;
declare const d: Der;
const ok: "yes" = d.has;
const copied: string = d.copy.extra;
const bad: "yes" = b.has;
