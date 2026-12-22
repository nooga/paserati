// expect: null,string,function,[object Object]
// `typeof x === "object"` keeps null and `object` and drops functions; the
// else branch keeps the rest.
function kind(x: string | null | (() => void) | object): string {
  if (typeof x === "object") {
    const o: object | null = x;
    if (o === null) return "null";
    return o.toString();
  }
  const rest: string | (() => void) = x;
  return typeof rest;
}
[kind(null), kind("a"), kind(() => {}), kind({})].join(",");
