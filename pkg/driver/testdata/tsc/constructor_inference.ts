// Type arguments of constructors, from arguments and context.
type El = El.V | El.T;
namespace El {
	export type V = undefined;
	export type T = string;
}
function f<C extends El>(c: C): C { return c; }
f(1);
class K<C extends El> {
	constructor(readonly c: C) { }
}
new K(1);
new K("a");
type Sh = {
	k: "a";
} | {
	k: "b";
};
namespace Sh {
	export const of = (): Sh => ({ k: "a" });
}
class M<S extends Sh> {
	constructor(s: S) { }
}
new M(Sh.of());
new M({ k: "a" });
new M({ k: "c" });
