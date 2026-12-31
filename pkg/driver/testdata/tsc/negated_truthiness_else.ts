// The other branch of a negated truthiness test.
function n1(s?: string) { if (!s) {
	s;
}
else {
	s.length;
} }
function n2(a?: string, b?: number) { if (!a || !b) {
	return;
} a.length; b.toFixed(); }
function n3(a?: string, b?: number) { if (!a || b === undefined) {
	a;
}
else {
	a.length;
	b.toFixed();
} }
const n4 = (s?: string) => !s ? 0 : s.length;
