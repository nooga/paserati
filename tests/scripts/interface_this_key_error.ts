// `keyof this` read through a derived interface has the derived one's keys.
// expect_compile_error: is not assignable to type '"key" | "value"'.
interface Base {
  value: number;
  key(): keyof this;
}
interface Der extends Base {
  extra: string;
}
declare const b: Base;
declare const d: Der;
const ok: "key" | "value" = b.key();
const bad: "key" | "value" = d.key();
