// A function declaration reads the declared type of what it captures.
export {};
function o() { type B = {
	n: number;
}; const x: B | null = { n: 2 }; x.n; function f() { x.n; } const g = () => x.n; }
namespace N {
	type B = {
		n: number;
	};
	const x: B | null = { n: 2 };
	x.n;
	const g = () => x.n;
	const o = { m() { return x.n; } };
	export function f() { x.n; }
}
