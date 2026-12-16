// skip-typecheck
// #738: `async(...)` that is not an arrow head is a call to a function named async.
function async(f: any) { return f; }
var a = async(1);
const b = [async(2), async((3)), async(4) + 1];
const c = async (x: number) => x * 2;
const r = [a, b, typeof c, c(5) instanceof Promise];
JSON.stringify(r);
// expect: [1,[2,3,5],"function",true]
