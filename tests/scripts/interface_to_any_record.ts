// expect: 1
// Any object type fits an index signature of any, an interface too.
interface User { id: number }
class Box { v = 1 }
const u: User = { id: 1 };
const a: Record<string, any> = u;
const b: { [key: string]: any } = new Box();
const c: { [P in string]: any } = u;
a.id;
