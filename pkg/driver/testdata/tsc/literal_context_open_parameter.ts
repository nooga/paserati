interface Comp { el: string; on(e: number): void } declare function reg2<T extends object>(c: T & Partial<Comp>): T; declare function reg3<T>(c: T & { on(e: number): void }): T; declare function reg4<T extends object>(c: T & { on?(e: number): void }): T;
reg2({ a: 1, on(e) { e.zzz; } });
reg2({ on(e) { e.zzz; } });
reg4({ a: 1, on(e) { e.zzz; } });
reg4({ a: 1, on(e) { e.zzz; }, b: "x", f: q => q });
reg2({ a: 1, on: (e) => { e.zzz; } });
reg3({ a: 1, on(e) { e.zzz; }, b: "x" });
