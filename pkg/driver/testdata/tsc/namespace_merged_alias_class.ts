// The alias and the namespace, used in a class.
type L<T> = L.Node<T> | null;
namespace L {
	export type Node<T> = {
		v: T;
		next: L<T>;
	};
	export const cons = <T,>(v: T, next: L<T>): L<T> => ({ v, next });
}
const l: L<number> = L.cons(1, null);
const l2: L<number> = { v: "a", next: null };
namespace O {
	export type S = O.K | 1;
	export type K = K.A;
	export namespace K {
		export type A = "a";
	}
}
const s: O.S = "b";
const k: O.K.A = "b";
l?.next?.v.toFixed();
namespace P {
	export type Q = Q.R | string;
	export namespace Q {
		export type R = number;
	}
}
const q: P.Q = true;
const r: P.Q.R = "x";
function h() { type T = {
	a: 1;
}; const t: T = { a: 2 }; }
