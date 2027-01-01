// Enum members widen where literals do.
enum E {
	A,
	B
}
enum S {
	X = "x",
	Y = "y"
}
const eo = { e: E.A, s: S.X, n: { e: E.A } };
eo.e = E.B;
eo.s = S.Y;
eo.n.e = E.B;
const ea = [E.A];
ea.push(E.B);
class C {
	e = E.A;
	static s = S.X;
	readonly r = E.A;
	private p = { e: E.A };
	m() { this.e = E.B; C.s = S.Y; this.p.e = E.B; }
}
const em = new Map([["a", E.A]]);
em.set("b", E.B);
function f() { return { e: E.A }; }
const fo = f();
fo.e = E.B;
function g() { return E.A; }
let go = g();
go = E.B;
const co = { e: E.A } as const;
co.e = E.B;
const k = E.A;
let kk = k;
kk = E.B;
const ko = { k };
ko.k = E.B;
let da: E.A = E.A;
let db = da;
db = E.B;
const dc = { da };
dc.da = E.B;
const st = { e: E.A as E };
st.e = E.B;
let t = true ? E.A : E.B;
t = E.B;
const tt = { t: Math.random() > 1 ? E.A : E.B };
tt.t = E.B;
const [x0] = [E.A];
let x1 = x0;
x1 = E.B;
let { e: q } = eo;
q = E.B;
declare function useS<T>(t: T): [
	T,
	(t: T) => void
];
const [v, setV] = useS(E.A);
setV(E.B);
const [w, setW] = useS({ e: E.A });
setW({ e: E.B });
eo.e = S.X;
ea.push(S.X);
const sw = { kind: E.A, v: 1 };
const need: {
	kind: E.A;
} = { kind: E.A };
const need2: {
	kind: E.A;
} = sw;
for (let i = E.A; i < 2; i++) { }
function df(e = E.A) { e = E.B; }
const gen = { f: (e = E.A) => e };
