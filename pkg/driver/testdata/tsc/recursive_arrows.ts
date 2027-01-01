// Annotated arrow functions that call themselves.
export const f1 = (n: number): string => { const z: number = f1; return f1(""); };
const g1 = (n: number): string => { const z: number = g1; return g1(""); };
let h1 = async (n: number): Promise<string> => { const z: number = h1; return h1(""); };
{
	const k1 = (n: number): string => { const z: number = k1; return k1(""); };
}
function w() { const k2 = <T,>(n: T[]): T => { const z: number = k2; return k2([n]); }; const k3 = function (n: number): string { return k3(""); }; }
const noann = (n: number) => { if (n)
	return noann(n - 1); return 1; };
const fwd = (): number => later(1) + 1;
const later = (s: string): number => 1;
const arr = (t: {
	c: any[];
}): number => Math.max(0, ...t.c.map(arr));
const ret = (n: number): typeof n => ret("");
