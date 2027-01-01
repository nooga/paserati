function cb(f?: (a: number) => number) {}
cb((a) => "x");
function cd(f: (a: number) => number = (a) => a) {}
cd((a) => "x");
function ce(f: ((a: number) => number) | undefined) {}
ce((a) => "x");
class K { constructor(private n: string = DEF, m: string = DEF) {} q(n: string = DEF) {} }
const DEF = "q";
type Opt = { cb?: (a: number) => number; n: number };
const o1: Opt = { cb: (a) => "x", n: 1 };
const o2: Opt = {
  cb:
    (a) =>
      "x",
  n: 1 };
const v1: ((a: number) => number) | undefined =
  (a) =>
    "x";
const v2: ((a: number) => number) | string = (a) => a.foo;
const v3: ((a: { x: 1 | 2 }) => { k: "a" }) | undefined = (a) => ({ k: "a" });
