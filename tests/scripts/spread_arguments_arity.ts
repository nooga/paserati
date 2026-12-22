// A spread tuple or array literal counts one argument per element; a spread
// of unknown length has to reach a rest parameter.
// expect: 3|a1|1,2,3|x:1,2|11
function add(a: number, b: number) { return a + b; }
function label(a: string, b?: number) { return a + (b ?? ""); }
function all(...r: number[]) { return r.join(","); }
function tagged(tag: string, ...r: number[]) { return tag + ":" + r.join(","); }
class Sum { total: number; constructor(a: number, b: number) { this.total = a + b; } }
class More extends Sum { constructor(p: [number, number]) { super(...p); } }
const pair: [number, number] = [1, 2];
const list = [2, 3];
[add(...pair), label(...["a", 1]), all(1, ...list), tagged("x", ...pair), new More([5, 6]).total].join("|");
