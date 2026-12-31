// Initial values and callbacks take the type argument of reduce as context.
const c = [1, 2].reduce<[
	number,
	number
]>((a, n) => [a[0] + n, a[1]], [0, 0]);
declare function r<U>(f: (u: U, x: number) => U, i: U): U;
const a = r<[
	number,
	number
]>((a, n) => [a[0] + n, a[1]], [0, 0]);
declare function r2<U>(f: (u: U, x: number) => U, i: U): U;
declare function r2(f: () => 1): 1;
const b = r2<[
	number,
	number
]>((a, n) => [a[0] + n, a[1]], [0, 0]);
const b2 = r2<[
	number[]
]>(([a], n) => [[...a, n]], [[]]);
declare function s1(f: (x: number) => [
	number,
	string
]): 1;
declare function s1(f: (x: string) => string): 2;
const d: 1 = s1(x => [x, "a"]);
const e = s1(x => { return [x, "b"]; });
