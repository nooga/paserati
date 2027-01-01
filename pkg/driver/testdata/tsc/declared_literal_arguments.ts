// Literal types written in annotations stay.
type Level = "low" | "high";
type Res<T> = {
	ok: true;
	value: T;
} | {
	ok: false;
	error: Error;
};
declare function unwrap<T>(r: Res<T>): T;
declare const rl: Res<Level>, ra: Res<"a">, rb: Res<boolean>, rt: Res<true>, rn: Res<1 | 2>;
declare function unb<T>(b: {
	v: T;
}): T;
declare const bl: {
	v: Level;
}, ba: {
	v: "a";
};
interface Box<T> {
	v: T;
}
declare const bx: Box<"a">;
declare function unx<T>(b: Box<T>): T;
declare const ol: {
	l: Level;
	k: "k";
};
declare function get<T, K extends keyof T>(t: T, k: K): T[K];
declare function first<T>(xs: {
	v: T;
}[]): T;
declare const xs: {
	v: "a";
}[];
const a1: Level = unwrap(rl);
const a2: "a" = unwrap(ra);
const a3: boolean = unwrap(rb);
const a4: true = unwrap(rt);
const a5: 1 | 2 = unwrap(rn);
const a6: Level = unb(bl);
const a7: "a" = unb(ba);
const a8: "a" = unx(bx);
const a9: Level = get(ol, "l");
const aa: "k" = get(ol, "k");
const ab: "a" = first(xs);
const ac = unb(ba);
const ad: "a" = ac;
const ae = unwrap(ra);
const af: "a" = ae;
const ag = unb({ v: "a" });
const ah: "a" = ag;
const ai = unb({ v: "a" as const });
const aj: "a" = ai;
const ak = unb({ v: bl.v });
const al: Level = ak;
const am = unb({ v: ba.v });
const an: "a" = am;
const k = "a";
const ao: "a" = unb({ v: k });
const ap = unb({ v: k });
const aq: "a" = ap;
