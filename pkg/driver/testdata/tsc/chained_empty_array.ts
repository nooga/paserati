// a = b = [] and other chained assignments.
export {};
type Nd = {
	type: "t";
	v: string;
} | {
	type: "if";
	then: Nd[];
	else?: Nd[];
};
let out: Nd[] = [];
declare const nd: Extract<Nd, {
	type: "if";
}>;
out = nd.else = [];
let a: number[], b: string[];
a = b = [];
a = [];
let x: number[] = (out = [], []);
let m: Map<string, number>, q: {
	k?: number[];
} = {};
const r = (q.k = []);
r.push(1);
const s = (q.k ??= []);
s.push("x");
const u: number[] = (q.k = [1]);
const t: string[] = (q.k = [1]);
let o: {
	a: number;
}, o2: {
	a: number;
	b?: string;
};
o2 = o = { a: 1 };
let y: "a" | "b", z: string;
z = y = "a";
y = z = "b";
let c1: [
	number,
	string
];
let c2: (number | string)[];
c2 = c1 = [1, "a"];
c1 = c2 = [1, "a"];
let f1: (x: number) => void, f2: (x: number) => void;
f1 = f2 = (x) => x.nope;
const mk = (q.k = null!);
const w = (a = []);
w.push(1);
const v: 0 = (a = []);
