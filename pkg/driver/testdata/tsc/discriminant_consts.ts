// Consts read from a discriminant, and conditions on variables nothing reassigns.
type S = {
	kind: "a";
	v: number;
} | {
	kind: "b";
	v: string;
};
function f(s: S) { const kind = s.kind; if (kind === "a")
	s.v.toFixed();
else
	s.v.trim(); switch (kind) {
	case "a":
		s.v.trim();
		break;
} let t = s; const isA = t.kind === "a"; if (isA)
	t.v.toFixed(); let u = s; const ub = u.kind === "a"; u = s; if (ub)
	u.v.toFixed(); }
class R {
	state!: S;
	m() { const { kind } = this.state; if (kind === "b")
		return this.state.v.trim(); return this.state.v.toFixed(); }
	n() { const k = this.state.kind; return k === "a" ? this.state.v.toFixed() : this.state.v.toFixed(); }
}
try { }
catch (e) {
	const isErr = e instanceof Error;
	if (isErr)
		e.message.trim();
	else
		e.message;
}
let w: string | undefined = [""].pop();
const has = w !== undefined;
if (has)
	w.trim();
let z: string | undefined = [""].pop();
const hz = z !== undefined;
z = undefined;
if (hz)
	z.trim();
