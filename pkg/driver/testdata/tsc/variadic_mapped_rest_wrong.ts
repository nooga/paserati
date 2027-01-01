// The same, with wrong arguments.
declare const la: {
	b: "a";
};
declare const lr: {
	ok: true;
	v: "a";
} | {
	ok: false;
};
declare function unw<T>(b: {
	b: T;
}): T;
declare function un2<T>(...b: {
	b: T;
}[]): T;
declare function un3<T>(b: {
	ok: true;
	v: T;
} | {
	ok: false;
}): T;
declare function un4<T>(b: () => {
	b: T;
}): T;
declare const fa: () => {
	b: "a";
};
declare function m<T>(o: {
	[K in keyof T]: {
		b: T[K];
	};
}): T;
const z1: 0 = unw(la);
const z2: 0 = un2(la);
const z3: 0 = un3(lr);
const z4: 0 = un4(fa);
const z5: 0 = m({ x: la });
const z6: 0 = m({ x: { b: "a" } });
const z7: 0 = unw({ b: "a" });
