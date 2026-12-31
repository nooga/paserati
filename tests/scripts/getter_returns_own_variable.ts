// expect: 6
// A getter may return the variable its object literal initializes; the
// members read through it have their types.
const node = { v: 1, get next() { return { v: node.v + 1 }; }, get self() { return node; } };
const pair = { n: 2, get other() { return back; } };
const back = { n: 3, get other() { return pair; } };
const n: number = node.self.next.v + pair.other.other.n;
n + node.self.self.v + back.n - pair.n;
