// Bindings of one pattern narrow each other.
type Action = {
	kind: "A";
	payload: number;
} | {
	kind: "B";
	payload: string;
};
function f1(a: Action) { const { kind, payload } = a; if (kind === "A") {
	payload.toFixed();
	payload.trim();
}
else {
	payload.trim();
	payload.toFixed();
} }
function f2({ kind, payload }: Action) { switch (kind) {
	case "A":
		payload.toFixed();
		return payload.trim();
	case "B": return payload.trim();
	default: const n: never = payload;
} }
type Res<T> = {
	ok: true;
	data: T;
	error?: undefined;
} | {
	ok: false;
	error: Error;
	data?: undefined;
};
declare function run(): Promise<Res<number[]>>;
async function f3() { const { ok, data, error } = await run(); if (!ok) {
	error.message;
	data.length;
	return;
} data.map(x => x.toFixed()); error.message; }
async function f4() { const { data, error } = await run(); if (error) {
	error.message;
	data.length;
	return;
} data.length; }
const f5 = ({ kind, payload }: Action) => kind === "A" ? payload.toFixed() : payload.trim();
const f6 = ({ kind, payload }: Action) => kind === "B" && payload.trim();
const f7 = ({ kind: k, payload: p }: Action) => { if (k !== "A")
	return p.trim(); return p.toFixed(); };
function f8(a: Action) { let { kind, payload } = a; if (kind === "A")
	payload.toFixed(); }
function f9({ kind, payload }: Action) { payload = 1; if (kind === "A")
	payload.toFixed(); if (kind === "B")
	payload.trim(); }
const red = (s: number, { kind, payload }: Action): number => { switch (kind) {
	case "A": return s + payload;
	case "B": return s + payload.length;
} };
[1].map(n => { const { kind, payload } = null! as Action; if (kind === "A") {
	const g = () => payload.toFixed();
	return g() + n;
} return payload.trim(); });
type T2 = [
	"a",
	number
] | [
	"b",
	string
];
function f10(t: T2) { const [k, v] = t; if (k === "a")
	v.toFixed();
else
	v.trim(); }
const f11 = (...[k, v]: T2) => k === "a" ? v.toFixed() : v.trim();
const f12: (...args: T2) => void = (k, v) => { if (k === "a")
	v.toFixed();
else
	v.trim(); };
