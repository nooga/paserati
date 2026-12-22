// expect: 4|1a|3|2|ab|6|2
// A rest parameter without a type takes the contextual signature's: its rest
// type, or a tuple of the parameters that are left.
type F<A extends any[], R> = (...args: A) => R;
const compose: <A extends any[], B, C>(f: F<A, B>, d: (b: B) => C) => F<A, C> = (f, d) => (...p) => d(f(...p));
function bindAll<A extends any[], B>(f: F<A, B>, d: (b: B) => void): F<A, void> { return (...p) => d(f(...p)); }

const label = (n: number, s: string) => n + s;
const tuple: (...a: [number, string]) => string = (...p) => label(...p);
const all: (n: number, s: string) => string = (...p) => label(...p);
const tail: (n: number, s: string) => string = (n, ...p) => label(n, ...p);
const optional: (n: number, s?: string) => number = (...p) => p.length;
const wrap = (...p: Parameters<typeof label>) => label(...p);

// A type parameter in a callback's rest position is the tuple of the
// argument's parameters.
declare function both<A extends any[], R>(f: (...a: A) => R, g: (...a: A) => void): (...a: A) => R;
const typed = () => [
  both(label, (...p) => label(...p)),
  both((n: number, s: string) => n, (...p) => label(...p)),
];
declare function handlers<T extends Record<string, (...a: any[]) => any>>(t: T, u: { [K in keyof T]?: (...p: Parameters<T[K]>) => void }): void;
const mapped = () => handlers({ label }, { label: (...p) => { label(...p); } });
function partial<X, A extends unknown[], R>(f: (x: X, ...a: A) => R, x: X) { return (...a: A) => f(x, ...a); }

let seen = 0;
bindAll((n: number) => n * 2, (n: number) => { seen = n; })(3);
[
  compose((a: number, b: number) => a + b, n => n + 1)(1, 2),
  all(1, "a"),
  compose(tuple, s => s.length)(10, "x"),
  optional(1, "b"),
  tail("a" as any, "b") && wrap("a" as any, "b"),
  seen,
  partial(label, 7)("z").length,
].join("|");
