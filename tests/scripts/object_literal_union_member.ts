// expect: red,undefined,1,undefined,big
// A property an object literal member of a union does not have reads as
// undefined there, so a `{}` fallback can be destructured.
interface Options { color: string; size?: string }
function pick(options?: Options) {
  const { color, size } = options || {};
  return color === undefined ? size : color;
}
function sizeOf(options?: Options): string | undefined {
  return (options ?? {}).size;
}
function arm(flag: boolean): number | undefined {
  return (flag ? { a: 1 } : { c: "s" }).a;
}
[pick({ color: "red" }), pick(), arm(true), arm(false), sizeOf({ color: "", size: "big" })].map(String).join(",");
