// An assignment used as a condition tests what it assigns to.
declare const re: RegExp;
let m: RegExpExecArray | null;
while ((m = re.exec("x"))) {
	const [, a] = m;
	a.trim();
}
while ((m = re.exec("x")) !== null) {
	const [, a] = m;
	a.trim();
}
if ((m = re.exec("x"))) {
	const [, a] = m;
	const { index } = m;
	index.toFixed();
}
function f(m2: RegExpExecArray | null) { if (m2) {
	const [, a] = m2;
} while (m2) {
	const [, a] = m2;
} }
