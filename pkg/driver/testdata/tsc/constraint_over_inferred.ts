// Callbacks for R extends Record<string, F<S>> where S is inferred first.
type CR<S> = (s: S, a: {
	type: string;
	payload: any;
}) => S;
declare function a1<S, R extends Record<string, CR<S>>, N extends string>(o: {
	name: N;
	initial: S;
	reducers: R;
}): N;
const r1: "t" = a1({ name: "t", initial: 1, reducers: { add: s => s } });
declare function a2<S, R extends Record<string, CR<S>>, N extends string>(o: {
	name: N;
	initial: S;
	reducers: R;
}): R;
const r2 = a2({ name: "t", initial: 1, reducers: { add: (s, a: {
			type: string;
			payload: string;
		}) => s } });
r2.add(1, { type: "", payload: "" });
r2.add(1, { type: "", payload: 1 });
declare function a3<S, R extends Record<string, CR<S>>>(o: {
	initial: S;
	reducers: R;
}): R;
const r3 = a3({ initial: 1, reducers: { add: (s, a: {
			type: string;
			payload: string;
		}) => s, c: () => 1 } });
r3.add(1, { type: "", payload: "" });
r3.add(1, { type: "", payload: 1 });
r3.c();
declare function a4<S, R extends Record<string, CR<S>>>(o: {
	initial: S;
	reducers: R;
}): {
	[K in keyof R]: Parameters<R[K]>[1] extends {
		payload: infer P;
	} ? P : never;
};
const r4 = a4({ initial: 1, reducers: { add: (s, a: {
			type: string;
			payload: string;
		}) => s } });
const z: string = r4.add;
const z2: number = r4.add;
declare function a5<S, N extends string>(o: {
	name: N;
	initial: S;
	f: (s: S) => S;
}): N;
const r5: "t" = a5({ name: "t", initial: 1, f: s => s });
declare function a6<S, R extends Record<string, CR<S>>, N extends string>(o: {
	name: N;
	initial: S;
	reducers: R;
}): {
	[K in keyof R & string]: `${N}/${K}`;
};
const r6 = a6({ name: "t", initial: 1, reducers: { add: s => s } });
const s6: "t/add" = r6.add;
r6.zz;
declare function a7<S, R extends Record<string, CR<S>>, N extends string>(o: {
	name: N;
	initial: S;
	reducers: R;
}): {
	n: N;
	k: keyof R;
	s: S;
};
const r7 = a7({ name: "t", initial: [] as number[], reducers: { add: s => [...s, 1], clear: () => [] } });
const s7: "t" = r7.n;
const k7: "add" | "clear" = r7.k;
r7.s[0].toFixed();
const k8: "x" = r7.k;
