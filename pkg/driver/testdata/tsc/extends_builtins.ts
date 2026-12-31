// Built-in and value bases with and without type arguments.
class G<T> {
	constructor(public v: T) { }
}
class H<T extends {
	id: number;
}> extends G<T[]> {
	ids() { return this.v.map(x => x.id); }
}
new H([{ id: 1 }]).ids()[0].trim();
declare const G2: {
	new <T>(v: T): G<T>;
};
class H2<T extends {
	id: number;
}> extends G2<T[]> {
}
new H2([{ id: 1 }]).v[0].id.trim();
class A1 extends Array<string> {
}
class M1 extends Map<string, number> {
}
class S1 extends Set {
}
class P1 extends Promise<void> {
}
class E1 extends Error {
}
class D1 extends Date {
}
class U8 extends Uint8Array {
}
class W extends WeakMap<object, string> {
}
new M1([["a", 1]]).get("a")!.toFixed();
