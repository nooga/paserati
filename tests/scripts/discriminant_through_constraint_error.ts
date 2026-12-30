// expect_compile_error: Property 'b' does not exist on type
type Shape = { kind: "a"; a: number } | { kind: "b"; b: string };
function read<T extends Shape>(value: T) {
  if (value.kind === "a") return value.b;
}
