// expect: 1 two + 3
// A discriminant narrows a type parameter by its constraint, the property it
// tests, and an object pattern reads through the constraint.
type Shape = { kind: "a"; a: number } | { kind: "b"; b: string };
function read<T extends Shape>(value: T): number | string {
  if (value[`kind`] === "a") {
    const { a } = value;
    return a;
  }
  return value.b;
}
type Op = { key: "+" | "-" } | { key: "*" | "/" };
function plus(op: "+"): string { return op; }
function show(op: Op): string {
  switch (op.key) {
    case "+": return plus(op.key);
  }
  return "";
}
function size<T extends { length: number }>(value: T): number {
  const { length } = value;
  return length;
}
read({ kind: "a", a: 1 }) + " " + read({ kind: "b", b: "two" }) + " " + show({ key: "+" }) + " " + size([1, 2, 3]);
