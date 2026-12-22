// expect: rest TypeError x,after,rest symbol TypeError x,after,spread TypeError x,after,rest proxy TypeError x,after,spread proxy TypeError x,after,rest null TypeError,after

// An exception thrown while object spread or rest copies properties is the one
// a getter or trap threw, and unwinds to a handler in a calling function.
const log: string[] = [];
function attempt(name: string, fn: () => any) {
  try {
    fn();
  } catch (e: any) {
    log.push(name + " " + e.name + (e.message === "x" ? " x" : ""));
  }
  log.push("after");
}
const boom = () => { throw new TypeError("x"); };
const thrower = (key: any) => Object.defineProperty({}, key, { get: boom, enumerable: true }) as any;
const proxy = () => new Proxy({ a: 1 }, { get: boom }) as any;
attempt("rest", () => { const { ...r } = thrower("a"); return r; });
attempt("rest symbol", () => { const { ...r } = thrower(Symbol("s")); return r; });
attempt("spread", () => ({ ...thrower("a") }));
attempt("rest proxy", () => { const { ...r } = proxy(); return r; });
attempt("spread proxy", () => ({ ...proxy() }));
attempt("rest null", () => { const { ...r } = null as any; return r; });
log.join();
