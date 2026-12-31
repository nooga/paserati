// Wrappers of functions: currying, debouncing, memoizing, piping.
function curry<T extends unknown[], U extends unknown[], R>(f: (...args: [
	...T,
	...U
]) => R, ...a: T) { return (...b: U) => f(...a, ...b); }
const fn1 = (a: number, b: string, c: boolean) => 0;
const c0 = curry(fn1);
c0(1, "a", true).toFixed();
c0(1);
const c1 = curry(fn1, 1);
c1("a", true);
c1(1, true);
const c2 = curry(fn1, 1, "a", true);
c2();
c2(1);
curry(fn1, "a");
function partial<A, B extends unknown[], R>(f: (a: A, ...b: B) => R, a: A): (...b: B) => R { return (...b) => f(a, ...b); }
partial(fn1, 1)("a", true);
partial(fn1, 1)(1, true);
partial(fn1, "a");
function debounce<A extends unknown[]>(f: (...a: A) => void, ms: number): (...a: A) => void { let t: ReturnType<typeof setTimeout> | undefined; return (...a) => { clearTimeout(t); t = setTimeout(() => f(...a), ms); }; }
const db = debounce((s: string, n?: number) => { }, 10);
db("a");
db("a", 1);
db(1);
db();
function memo<A extends unknown[], R>(f: (...a: A) => R): (...a: A) => R { const m = new Map<string, R>(); return (...a: A) => { const k = JSON.stringify(a); if (!m.has(k))
	m.set(k, f(...a)); return m.get(k)!; }; }
memo((a: number, b: number) => a + b)(1, 2).toFixed();
memo((a: number) => a)("x");
function call<A extends any[], R>(f: (...a: A) => R, ...a: A): R { return f(...a); }
call((a: number, b: string) => a, 1, "s").toFixed();
call((a: number, b: string) => a, 1, 2);
call((a: number, b: string) => a, 1);
call((a, b) => a + b, 1, 2).toFixed();
call(Math.max, 1, 2, 3);
call((...n: number[]) => n.length, 1, 2);
call((a: number, b?: string) => a, 1);
call(() => 1).toFixed();
const args: [
	number,
	string
] = [1, "a"];
call((a: number, b: string) => a, ...args);
async function retry<A extends unknown[], R>(f: (...a: A) => Promise<R>, n: number, ...a: A): Promise<R> { return f(...a); }
retry(async (u: string) => u.length, 3, "x").then(v => v.toFixed());
retry(async (u: string) => u.length, 3, 1);
function last<A extends unknown[]>(f: (...a: [
	...A,
	() => void
]) => void) { return (...a: A) => f(...a, () => { }); }
last((a: number, cb: () => void) => { })(1);
last((a: number, cb: () => void) => { })("a");
function pipe<A extends any[], B, C>(f: (...a: A) => B, g: (b: B) => C): (...a: A) => C { return (...a) => g(f(...a)); }
pipe((a: number, b: number) => a + b, n => n.toFixed())(1, 2).trim();
pipe(parseInt, n => n + 1)("1", 10);
pipe(parseInt, n => n.trim());
