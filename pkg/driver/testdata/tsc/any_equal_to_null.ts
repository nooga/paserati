// Comparing an any with a value does not narrow it, and assigning to one ends a narrowing.
declare var s: any;
function f1(t: any) { if (t == null) {
	t.a = 1;
	const n: string = t;
} }
function f2(t: any) { if (t === null) {
	t.a = 1;
	const n: string = t;
} }
function f3(t: any) { if (t === undefined) {
	t.a = 1;
	const n: string = t;
} }
function f4(t: any) { if (!t) {
	t.a = 1;
	const n: string = t;
} }
function f5(t: any) { if (t === 1) {
	t.a = 1;
	const n: string = t;
} }
function f6(t: any) { if (t.k == null) {
	t.k.a = 1;
	const n: string = t.k;
} }
function f7(t: any) { if (t == null) {
	t = s.q;
	t.a = 1;
	const n: string = t;
} }
function f8(t: any) { if (typeof t === "undefined") {
	t.a = 1;
	const n: string = t;
} }
function f9(t: any) { if (typeof t === "undefined") {
	t = s.q;
	t.a = 1;
	const n: string = t;
} }
function g1(t: any) { switch (t) {
	case null:
		t.a = 1;
		const n: string = t;
} }
function g2(t: any) { if (t != null) {
	t.a = 1;
}
else {
	t.a = 1;
	const n: string = t;
} }
function g3(t: any) { if (typeof t === "string") {
	t = s.q;
	t.a = 1;
	const n: number = t;
} }
function g4(t: any) { if (t !== undefined && t !== null)
	return; t.a = 1; }
function g5(t: any) { t = t || {}; if (t == undefined)
	t = {}; t.a = 1; }
