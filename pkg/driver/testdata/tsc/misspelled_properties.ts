// Excess properties close to a known one.
const a: {
	cause?: number;
} = { caus: 1 };
declare function f(a: string, o?: {
	cause?: number;
}): void;
f("a", { caus: 1 });
declare function g(a: string, o?: {
	cause?: number;
}): void;
declare function g(a: string): void;
g("a", { caus: 1 });
new Error("a", { caus: 1 });
interface EO {
	cause?: unknown;
}
declare const C: {
	new (m?: string, o?: EO): object;
	new (m?: string): object;
};
new C("a", { caus: 1 });
type S = {
	kind: "a";
	radius: number;
} | {
	kind: "b";
	side: number;
};
const s1: S = { kind: "a", radus: 1 };
const s2: {
	width: number;
} = { width: 1, heigth: 2 };
const s3: {
	opts: {
		color?: string;
	};
} = { opts: { colour: "a" } };
const s4: {
	color?: string;
} = { "colour": "a" };
function r(): {
	name?: string;
} { return { nmae: "x" }; }
const s5 = { nme: "a" } satisfies {
	name?: string;
};
const s6: {
	color?: string;
}[] = [{ colr: "x" }];
const s7: {
	items: {
		id: number;
	}[];
} = { itmes: [] };
