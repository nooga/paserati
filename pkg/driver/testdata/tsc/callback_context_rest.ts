interface Comp { el: string; on(e: number): void }
declare function reg3<T>(c: T & { on(e: number): void }): T;
reg3({ a: 1, on(e) { e.zzz; }, b: "x" });
reg3({ a: 1, on: e => { e.zzz; }, f: q => q });
declare function reg2<T extends object>(c: T & Partial<Comp>): T;
declare function reg9<T>(c: T): T;
reg9({ a: 1, f: x => x }); reg9({ f: x => x }); reg9({ f(x) { } });
declare function reg10<T extends Record<string, (n: number) => void>>(c: T): T;
reg10({ f: x => x.zzz, g(y) { y.zzz; } });
declare function reg11<T extends { on?(n: number): void }>(c: T): T;
reg11({ a: 1, on: x => x.zzz, g(y) { y.zzz; } });
declare function reg12<T>(c: T & { [k: string]: (e: number) => void }): T;
reg12({ on: x => x.zzz });
