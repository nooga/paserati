// A type alias and a namespace of one name.
type A = A.V | string;
namespace A {
	export type V = undefined;
}
const a: A = "x";
type B = B.V | string;
namespace B {
	export type V = number;
	export const q = 1;
}
const b: B = "x";
type C = string;
namespace C {
	export type V = number;
}
const c: C = "x";
namespace D {
	export type V = number;
}
type D = D.V | string;
const d: D = "x";
type E = {
	v: E.V;
};
namespace E {
	export type V = number;
}
const e: E = { v: 1 };
interface F {
	v: F.V;
}
namespace F {
	export type V = number;
}
const f: F = { v: 1 };
const z: 0 = a;
