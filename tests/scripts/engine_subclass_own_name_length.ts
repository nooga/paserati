// skip-typecheck
// expect: R,1,Z,3
class P {}
Object.defineProperty(P, "name", { value: "Z" });
Object.defineProperty(P, "length", { value: 3 });
class R extends P {}
function A(x) {}
Object.setPrototypeOf(A, P);
[R.name, A.length, P.name, P.length].join();
