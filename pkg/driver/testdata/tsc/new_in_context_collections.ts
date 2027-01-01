// new Map and new Set where a type is expected.
type E = {
	id: string;
};
type N<T extends E> = Omit<T, "id">;
interface U extends E {
	roles: Set<"a" | "b">;
	m?: Map<string, "x" | "y">;
}
declare class R<T extends E> {
	create(d: N<T>): T;
}
declare const r: R<U>;
r.create({ roles: new Set(["a"]) });
r.create({ roles: new Set(["c"]) });
const u: N<U> = { roles: new Set(["a"]) };
declare function f(d: Omit<U, "id">): void;
f({ roles: new Set(["a"]) });
r.create({ roles: new Set(["a"]), m: new Map([["k", "x"]]) });
class V extends R<U> {
	m() { this.create({ roles: new Set(["a"]) }); }
	static s() { const v = new this(); v.create({ roles: new Set(["a"]) }); const w = new V(); w.create({ roles: new Set(["a"]) }); }
}
declare function g(d: {
	roles: Set<"a" | "b">;
}): void;
g({ roles: new Set(["a"]) });
for (let i = 0; i < 2; i++)
	r.create({ roles: new Set(["a"]) });
