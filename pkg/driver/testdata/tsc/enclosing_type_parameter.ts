// Callbacks over arrays of the enclosing function's T.
const s1 = <T,>(xs: readonly T[], f: (x: T) => number) => xs.reduce((n, x) => n + f(x), 0);
const s2 = <T,>(xs: T[], f: (x: T) => number) => xs.reduce((n, x) => n + f(x), 0);
function s3<T>(xs: readonly T[], f: (x: T) => number): number { return xs.reduce((n, x) => n + f(x), 0); }
function s4<T>(xs: T[]) { return xs.reduce((n, x) => n + 1, 0); }
function s5<T>(xs: T[]) { return xs.reduce((m, x) => { m.push(x); return m; }, [] as T[]); }
function s6<T>(xs: T[], f: (x: T) => string) { return xs.reduce((s, x) => s + f(x), ""); }
const z1: "" = s1([1], (x) => x);
const z2: "" = s4([1]);
const z3: 0 = s6([1], String);
function s7<T extends number>(xs: T[]) { return xs.reduce((n, x) => n + x, 0); }
function s8<T>(xs: T[]) { return xs.reduceRight((n, x) => n + 1, 0); }
function s9<T>(xs: T[]) { return xs.reduce((a, b) => a); }
function s10<T>(xs: T[], i: T) { return xs.reduce((a, b) => b, i); }
function s11<T>(xs: T[]) { return xs.reduce((a, b) => a && !!b, true); }
