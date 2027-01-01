// Functions, interfaces and classes have no implicit index signature.
export {};
namespace Plain {
	type R = {
		[k: string]: number;
	};
	const a: R = () => 1;
	const b: R = new Date();
	interface I {
		a: number;
	}
	declare const i: I;
	const c: R = i;
	class K {
		a = 1;
	}
	const d: R = new K();
	type L = {
		a: number;
	};
	declare const l: L;
	const e: R = l;
	const f: R = { g: () => 1 };
	const h: R = [];
	const j: R | string = () => 1;
	const k: R | string[] = new Date();
	const m: R | null = i;
	const n: {
		[k: string]: R | string;
	} = { z: () => 1 };
	const o: (R | string)[] = [new Date()];
}
namespace Recursive {
	type J = number | J[] | {
		[k: string]: J;
	};
	const a: J = new Date();
	const b: J = () => 1;
	const c: J[] = [new Date()];
	const d: J[] = [1, new Date()];
	interface I {
		a: number;
	}
	declare const i: I;
	const e: J = i;
	const f: J[] = [1, i];
	type Q = {
		[k: string]: J;
	};
	const g: Q = new Date();
	const h: Q = i;
}
