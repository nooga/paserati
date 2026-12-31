// Members and assignability of Function.
type P = Pick<[
	number
], 'length'>;
declare const b: P;
const n: null = b.length;
declare const f: Function;
const pr: {
	prototype: any;
} = f;
f.prototype;
(f as {
	prototype: unknown;
}).prototype;
function g(v: unknown) { if (typeof v === "function") {
	return (v as {
		prototype: unknown;
	}).prototype;
} }
const f1: () => void = f;
const f2: new (x: number) => string = f;
const f3: {
	(a: string): number;
	x: 1;
} = f;
class C {
}
const r: () => void = new C().constructor;
const f4: string = f;
function call(cb: (x: number) => void) { }
call(f);
const fs: Function[] = [() => 1, C];
fs.forEach(g => g());
const f5: {
	a: 1;
} = f;
