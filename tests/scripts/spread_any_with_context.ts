// expect: 3:a:2
// A literal that spreads a value of type any is any, whatever its context.
interface Point { x: 1; y: string; f(): number }
const loose: any = { x: 3, y: "a", f() { return 2; } };
const p: Point = { ...loose };
const q: Point = { ...loose, x: 3 };
function take(o: Point & { z?: number }) { return o.f(); }
`${q.x}:${p.y}:${take({ ...loose, y: 1 })}`;
