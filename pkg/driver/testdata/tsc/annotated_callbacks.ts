// Callbacks with a written return type.
const z1 = <A, B>(a: A[], b: B[]) => a.map((x, i): [
	A,
	B
] => [x, b[i]]);
z1([1], ["a"])[0][1].trim();
const q1: 0 = z1;
const z2 = <A, B>(a: A[], b: B[]) => a.slice(0, 1).map((x, i): [
	A,
	B
] => [x, b[i]]);
z2([1], ["a"])[0][1].trim();
const q2: 0 = z2;
const z3 = <A, B>(a: A[], b: B[]): [
	A,
	B
][] => a.map((x, i) => [x, b[i]]);
z3([1], ["a"])[0][1].trim();
function z4<A, B>(a: A[], b: B[]) { return a.map((x, i) => [x, b[i]] as const); }
z4([1], ["a"])[0][1].trim();
const p = <A>(a: A) => (a ? [[a, "s"] as [
		A,
		string
	]] : []);
p(1)[0][1].trim();
const e = z1([1], ["a"]);
const e0 = e[0];
const q3: 0 = e0;
const q4: 0 = e0[1];
const q5: 0 = e[0][1];
const q6: 0 = z1([1], ["a"])[0];
const q7: 0 = z1([1], ["a"])[0][1];
