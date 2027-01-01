// A default value takes undefined out of a parameter's type.
export {};
function a1(s: string | undefined = "x") { return s.trim(); }
function a2<S>(d: S, s: S | undefined = d): S { return s; }
function a3<S extends object>(s: S | undefined = {} as S): S { return s; }
const a4 = <S,>(d: S) => (s: S | undefined = d): S => s;
function a5<S>(d: S, s?: S): S { return s; }
class A<S> {
	constructor(d: S, readonly s: S | undefined = d) { const x: S = s; const y: S = this.s; }
}
function a6(o: {
	a: number;
} | undefined | null = { a: 1 }) { o.a; }
const a7 = { m<S>(d: S, s: S | undefined = d): S { return s; } };
function a8<S>(d: S, s: S | undefined = undefined): S { return s; }
function b1(s: string | undefined = "x") { s = undefined; s = "y"; s.trim(); s = 1; }
function b2(s: string | undefined = "x") { for (const c of [1]) {
	s = s + c;
} return s.length; }
class B {
	m(s: string | undefined = "", { a }: {
		a?: string;
	} = {}) { s.trim(); a.trim(); }
	static k = (o: {
		x?: number;
	} | undefined = {}) => o.x;
}
let x1: string = b3();
function b3(s: string | undefined = "x") { return s; }
declare const mu: string | undefined;
function b4(s: string | undefined = mu) { s.trim(); }
const b5: (s?: string) => string = (s: string | undefined = "x") => s;
b1(undefined);
b1();
[undefined, "a"].map((s: string | undefined = "z") => s.trim());
function b6(cb: (() => void) | undefined = () => { }) { cb(); return () => cb(); }
// A default of undefined or null alone.
function c1(a = undefined) { const s: string = a; }
const c2 = (a = undefined) => { const s: string = a; };
function c3(a = undefined, b = null) { a.x; return b; }
c3(undefined, null);
c3(1);
const c4: string = c3();
