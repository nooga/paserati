// `typeof f` where the return type of f is inferred.
function make() { return { a: 1, b: "x" }; }
type State = ReturnType<typeof make>;
const s: State = { a: 1, b: "y" };
const bad: State = { a: "q", b: "y" };
const n: null = s;
type Make = typeof make;
const m: Make = () => ({ a: 1, b: "" });
m().a.trim();
class Uses {
	st: State = make();
	f() { return this.st.a.trim(); }
}
function takes(s: State) { return s.b.toFixed(); }
const init = { x: 1 };
function reducer(st: typeof init, d: number) { return { ...st, d }; }
type RS = ReturnType<typeof reducer>;
const rs: RS = { x: 1, d: 2 };
rs.d.trim();
interface Store {
	state: ReturnType<typeof reducer>;
}
declare const store: Store;
store.state.x.trim();
async function load() { return [1, 2]; }
type Loaded = Awaited<ReturnType<typeof load>>;
const l: Loaded = [1];
l.map(v => v.trim());
type Params = Parameters<typeof reducer>[1];
const pp: Params = "a";
const arrow = (x: number) => ({ x });
type AR = ReturnType<typeof arrow>;
const ar: AR = { x: "1" };
type AA = {
	[K in "a"]: ReturnType<typeof make>;
};
const aa: AA = { a: { a: 1, b: 2 } };
