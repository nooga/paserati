// Annotated callbacks, more.
declare const a: number[];
const q1: 0 = a.map((x): [
	number,
	string
] => [x, "a"]);
const q2: 0 = a.map((x, i): [
	number,
	string
] => [x, "a"]);
declare function mp<T, U>(a: T[], f: (x: T) => U): U[];
const q3: 0 = mp(a, (x): [
	number,
	string
] => [x, "a"]);
function f<A, B>(a: A[], b: B) { const q4: 0 = a.map((x): [
	A,
	B
] => [x, b]); return a.map((x): [
	A,
	B
] => [x, b]); }
const q5: 0 = f;
const g = <A, B>(a: A[], b: B) => a.map((x): [
	A,
	B
] => [x, b]);
const q6: 0 = g;
const h = <A, B>(a: A[], b: B) => { const q7: 0 = a.map((x): [
	A,
	B
] => [x, b]); return a.map((x): [
	A,
	B
] => [x, b]); };
const q8: 0 = h;
const k = (a: number[]) => a.map((x): [
	number,
	string
] => [x, "s"]);
const q9: 0 = k;
const k2 = (a: number[]) => a.map(function (x): [
	number,
	string
] { return [x, "s"]; });
const r1: 0 = k2;
const k3 = (a: number[]) => a.map((x): {
	a: 1 | 2;
} => ({ a: 1 }));
const r2: 0 = k3;
const r3 = k(a)[0][1].trim();
