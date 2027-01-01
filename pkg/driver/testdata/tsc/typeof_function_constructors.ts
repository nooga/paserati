// typeof x === "function" with class values.
type C<T> = new (...a: any[]) => T;
type F<T> = (...a: any[]) => T;
type K<T> = {
	key: symbol;
	t?: T;
};
function k1<T>(k: K<T> | C<T>) { const s: 0 = typeof k === "function" ? k : k.key; }
function k2<T>(k: K<T> | F<T>) { const s: 0 = typeof k === "function" ? k : k.key; }
function k3(k: K<string> | C<string>) { const s: 0 = typeof k === "function" ? k : k.key; if (typeof k !== "function") {
	k.key;
	return;
} new k(); }
function k4(k: K<string> | (abstract new () => object)) { if (typeof k === "function") {
	k.prototype;
}
else
	k.key; }
class Foo {
	a = 1;
	static s = 2;
}
type Prov = typeof Foo | {
	make(): Foo;
} | (() => Foo);
function k5(p: Prov) { if (typeof p === "function") {
	const z: 0 = p;
}
else {
	p.make().a;
} switch (typeof p) {
	case "function":
		const q: 0 = p;
		break;
	default: p.make();
} }
function k6(p: {
	use: C<string> | {
		v: 1;
	};
}) { if (typeof p.use === "function")
	new p.use(); return typeof p.use === "object" ? p.use.v : new p.use(); }
