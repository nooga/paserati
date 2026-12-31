declare const b: { x: number; lit: "a" };
let s = { ...b, n: 1, m: "x" };
s = { ...s, n: 2 }; s = { ...s, m: "y" };
function upd(st: { x: number }) { return { ...st, count: 0, on: false }; }
let st = upd(b); st = { ...st, count: st.count + 1, on: true };
class Q { state = { ...b, n: 0 }; inc() { this.state = { ...this.state, n: this.state.n + 1 }; } }
const list = [{ ...b, k: "one" }]; list.push({ ...b, k: "two" });
const m = new Map([["a", { ...b, k: 1 }]]); m.set("b", { ...b, k: 2 });
let u = [1, 2].map(n => ({ ...b, v: 0, n })); u = u.map(e => ({ ...e, v: 5 }));
const { n: dn } = { ...b, n: 1 }; let dd = dn; dd = 5;
let w = { ...{ q: 1 } }; w = { q: 2 };
let y = { ...b, inner: { z: 1 } }; y = { ...y, inner: { z: 2 } };
