// expect: 10 20 3 ok
// A namespace may export a member with the namespace's own name.
namespace A {
  export var A = 10;
  var doubled = A * 2;
  export function twice() { A = A + 0; return doubled; }
}
namespace M.inner {
  export function M() { return 1; }
  export const inner = () => M() + 2;
}
namespace M.inner {
  export const ok = "ok";
  export const same = inner();
}
`${A.A} ${A.twice()} ${M.inner.same} ${M.inner.ok}`;
