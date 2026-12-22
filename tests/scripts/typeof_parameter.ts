// `typeof param` names a parameter in every signature form.
// expect: 7
function same(a: number, b: typeof a): typeof b { return b; }
type Pair = (x: string, y: typeof x) => typeof x;
const join: Pair = (x, y) => x + y;
interface Copy { copy(v: number, w: typeof v): typeof v; }
const c: Copy = { copy(v, w) { return v + w; } };
c.copy(same(1, 2), join("a", "b").length + 3);
