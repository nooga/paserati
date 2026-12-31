// Destructuring a union of tuples.
type T2 = [
	"a",
	number
] | [
	"b",
	string
];
function f10(t: T2) { const [k, v] = t; const q: null = v; const w: null = k; }
