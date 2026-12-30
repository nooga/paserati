// A homomorphic mapped type in a call's result maps the elements of the
// array or tuple inferred, and each member of a union.
// expect: 1
function box<T extends readonly unknown[]>(v: T): { [K in keyof T]: [T[K]] } {
  return v.map((x) => [x]) as any;
}
type Lists<T> = { [K in keyof T]?: T[K][] };
declare const tuple: readonly [1, "a"];
declare const loose: any;

function check(record: Lists<string | { [K in string]: number }>) {
  const t: readonly [[1], ["a"]] = box(tuple);
  // @ts-expect-error
  const t2: readonly [["a"], [1]] = box(tuple);
  const a: [any][] = box(loose);
  // @ts-expect-error
  const a2: number = box(loose);
  record = "a primitive maps to itself";
  record = { x: [1] };
  // @ts-expect-error
  record = { x: 1 };
}
box([1, 2])[0][0];
