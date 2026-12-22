// The false branch of a chain test says nothing about the receiver.
// expect_compile_error: 'o' is possibly 'undefined'
function f(o: { p: string } | undefined) {
  if (o?.p === "a") return 1;
  return o.p.length;
}
f(undefined);
