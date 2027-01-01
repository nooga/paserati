// Callbacks for R extends Record<string, F<S>> in arguments of their own.
type CR<S> = (s: S, a: {
	payload: any;
}) => S;
declare function b1<S, R extends {
	add: CR<S>;
}>(i: S, r: R): R;
const q1 = b1(1, { add: (s, a: {
		payload: string;
	}) => s });
const z1: 0 = q1;
declare function b2<S, R extends Record<string, CR<S>>>(i: S, r: R): R;
const q2 = b2(1, { add: (s, a: {
		payload: string;
	}) => s });
const z2: 0 = q2;
declare function b3<S, R extends Record<string, (s: S) => S>>(i: S, r: R): R;
const q3 = b3(1, { add: s => s });
const z3: 0 = q3;
declare function b4<R extends Record<string, (s: number) => number>>(r: R): R;
const q4 = b4({ add: s => s });
const z4: 0 = q4;
declare function b5<S, R extends Record<string, (s: S) => S>>(o: {
	i: S;
	r: R;
}): R;
const q5 = b5({ i: 1, r: { add: s => s } });
const z5: 0 = q5;
declare function b6<R extends Record<string, (s: number) => number>>(o: {
	r: R;
}): R;
const q6 = b6({ r: { add: s => s } });
const z6: 0 = q6;
declare function b7<S, R extends Record<string, (s: S) => S>>(o: {
	i: S;
	r: R;
}): R;
const q7 = b7({ i: 1, r: { add: (s: number) => s } });
const z7: 0 = q7;
