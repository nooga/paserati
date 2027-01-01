// A conditional type that checks against what the one around it infers.
type X<A> = A extends {
	payload: infer P;
} ? unknown extends P ? 1 : 2 : never;
const x1: X<{
	payload: string;
}> = 2;
const x2: X<{
	payload: any;
}> = 1;
const x3: X<{
	payload: unknown;
}> = 1;
type Y<R> = {
	[K in keyof R]: R[K] extends {
		payload: infer P;
	} ? unknown extends P ? 1 : 2 : never;
};
declare const y: Y<{
	a: {
		payload: string;
	};
	b: {
		payload: any;
	};
}>;
const y1: 2 = y.a;
const y2: 1 = y.b;
type Z<R extends Record<string, (s: any, a: {
	payload: any;
}) => any>> = {
	[K in keyof R]: Parameters<R[K]>[1] extends {
		payload: infer P;
	} ? unknown extends P ? 1 : 2 : never;
};
declare const z: Z<{
	a: (s: 1, a: {
		payload: string;
	}) => 1;
	b: () => 2;
}>;
const z1: 2 = z.a;
const z2: 1 = z.b;
type W<F extends (s: any, a: {
	payload: any;
}) => any> = Parameters<F>[1] extends {
	payload: infer P;
} ? unknown extends P ? 1 : 2 : never;
const w1: W<(s: 1, a: {
	payload: string;
}) => 1> = 2;
const w2: W<() => 2> = 1;
type V<F extends {
	payload: any;
}> = F extends {
	payload: infer P;
} ? P extends string ? 1 : 2 : never;
const v1: V<{
	payload: string;
}> = 1;
const v2: V<{
	payload: number;
}> = 2;
type U<R extends Record<string, {
	payload: any;
}>> = {
	[K in keyof R]: R[K] extends {
		payload: infer P;
	} ? unknown extends P ? 1 : 2 : never;
};
declare const u: U<{
	a: {
		payload: string;
	};
}>;
const u1: 2 = u.a;
