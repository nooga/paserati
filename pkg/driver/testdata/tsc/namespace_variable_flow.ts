// Variables of a namespace body narrow as they are assigned.
export {};
namespace N {
	type B = {
		n: number;
	};
	const x: B | null = { n: 2 };
	x.n;
	let y: string | number = 1;
	y.toFixed();
	const { n } = x;
	export const z: B | null = { n: 2 };
	z.n;
	function f() { x.n; }
}
namespace M {
	let s: string | null = null;
	s.length;
	s = "a";
	s.length;
	function g() { s = null; }
	g();
	if (s)
		s.length;
	while (s !== null) {
		s = s.length ? null : "x";
	}
	s.length;
	export let t: number | undefined;
	t = 3;
	t.toFixed();
	t = undefined;
	t.toFixed();
}
M.t.toFixed();
