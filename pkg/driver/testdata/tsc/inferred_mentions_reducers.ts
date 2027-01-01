// Payload types taken from reducers.
declare function f(a?: string, ...r: any[]): void;
f(undefined, 1);
function g(a?: string, ...r: number[]) { }
g(undefined, 1);
type CR = (s: number, a: {
	type: string;
	payload: any;
}) => number;
declare function c1<R extends Record<string, CR>, N extends string>(o: {
	name: N;
	reducers: R;
}): {
	[K in keyof R & string]: Parameters<R[K]>[1] extends {
		payload: infer P;
	} ? unknown extends P ? () => {
		type: `${N}/${K}`;
	} : (payload: P) => {
		type: `${N}/${K}`;
		payload: P;
	} : never;
};
const t1 = c1({ name: "t", reducers: { add: (s, a: {
			type: string;
			payload: string;
		}) => 1 } });
t1.add("x");
const y1: "t/add" = t1.add("x").type;
declare function c2<R extends Record<string, CR>, N extends string>(o: {
	name: N;
	reducers: R;
}): {
	[K in keyof R & string]: `${N}/${K}`;
};
const t2 = c2({ name: "t", reducers: { add: (s, a: {
			type: string;
			payload: string;
		}) => 1 } });
const y2: "t/add" = t2.add;
declare function c3<R extends Record<string, CR>>(o: {
	reducers: R;
}): {
	[K in keyof R & string]: Parameters<R[K]>[1] extends {
		payload: infer P;
	} ? P : never;
};
const t3 = c3({ reducers: { add: (s, a: {
			type: string;
			payload: string;
		}) => 1, two: (s: number, a: {
			type: string;
			payload: Date;
		}) => 1, clear: s => 2, none: () => 3 } });
t3.add.trim();
t3.two.getTime();
declare function c4<R extends Record<string, CR>>(o: {
	reducers: R;
}): R;
const t4 = c4({ reducers: { add: (s, a: {
			type: string;
			payload: string;
		}) => 1, clear: () => 2 } });
t4.add(1, { type: "", payload: "" });
t4.add(1, { type: "", payload: 1 });
declare function c5<R extends Record<string, CR>>(o: {
	reducers: R;
}): {
	[K in keyof R & string]: Parameters<R[K]>[1] extends {
		payload: infer P;
	} ? unknown extends P ? 1 : 2 : never;
};
const t5 = c5({ reducers: { add: (s, a: {
			type: string;
			payload: string;
		}) => 1, clear: () => 2, an: (s, a) => 1 } });
const y5: 2 = t5.add;
const y6: 1 = t5.clear;
const y7: 1 = t5.an;
