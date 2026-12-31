// Variables without an annotation that a nested namespace exports, and `this` in
// the fields of a class in a namespace.
namespace A {
	class C {
		self = this;
		me: C = this;
		n = 1;
		k = this.n + 1;
		f = () => this.n;
	}
	new C().k.toFixed();
	export class D {
		a = [this.x()];
		x() { return 1; }
	}
}
namespace A {
	namespace N {
		export let p = "a";
		export const q = 1;
	}
	const a: string = N.p;
	const b: null = N.q;
}
namespace B {
	namespace M {
		export let p = [1].map(x => x);
	}
	const c: null = M.p;
	export namespace O {
		export let r = 1;
	}
	const d: null = O.r;
}
namespace E {
	namespace N {
		export const p = id("x");
	}
	function id<T>(t: T) { return t; }
	const b: null = N.p;
}
namespace F {
	declare function id<T>(t: T): T;
	namespace N {
		export let p = id("x");
		export let q = id(1);
	}
	const b: null = N.p;
	const c: null = N.q;
}
namespace G {
	namespace N {
		export let p = 1;
		export let r = p;
	}
	const b: null = N.p;
	const c: null = N.r;
}
{
	const z = 1;
}
