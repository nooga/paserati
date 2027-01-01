// Literals under satisfies stay.
type Ep = {
	m: "G" | "P";
	n?: number;
	f?: (x: number) => "u" | "v";
};
const a = { m: "G" } satisfies Ep;
const z1: 0 = a;
const a2: Ep = a;
const b = { x: { m: "G", n: 1 } } satisfies Record<string, Ep>;
const z2: 0 = b;
const b2: Record<string, Ep> = b;
const c = { x: { m: "G", n: 1 }, y: { m: "P", f: x => "u" } } satisfies {
	[k: string]: Ep;
};
const z3: 0 = c;
const b3: Ep = c.y;
const d = [{ m: "G" }, { m: "P" }] satisfies Ep[];
const z4: 0 = d;
const b4: Ep[] = d;
const e = ["a", "b"] satisfies ("a" | "b" | "c")[];
const z5: 0 = e;
const f = "a" satisfies "a" | "b";
const z6: 0 = f;
let g = "a" satisfies string;
const z7: 0 = g;
let h = { k: "a" } satisfies {
	k: string;
};
const z8: 0 = h;
const i = [1, "a"] satisfies [
	number,
	string
];
const z9: 0 = i;
const j = { p: [1, 2] } satisfies Record<string, [
	number,
	number
] | string>;
const y1: 0 = j;
const k = { on: true, t: [["a", 1]] } satisfies {
	on: boolean;
	t: [
		string,
		number
	][];
};
const y2: 0 = k;
let l = { m: "G" } satisfies Ep;
const y3: 0 = l;
const m = { m: "G", zz: 1 } satisfies Ep;
const n = { ...a, n: 2 } satisfies Ep;
const y4: 0 = n;
const o = { m: Math.random() > 1 ? "G" : "P" } satisfies Ep;
const y5: 0 = o;
const q = { m: "G" } as const satisfies Ep;
const y6: 0 = q;
export default { m: "G" } satisfies Ep;
function r() { return { m: "G" } satisfies Ep; }
const y7: 0 = r();
const s = { h: (m: string) => m } satisfies Record<string, (...a: any[]) => unknown>;
const y8: 0 = s;
const t = (x => x.toFixed()) satisfies (x: number) => string;
const y9: 0 = t;
enum En {
	A
}
const u = { e: En.A } satisfies {
	e: En;
};
const x1: 0 = u;
