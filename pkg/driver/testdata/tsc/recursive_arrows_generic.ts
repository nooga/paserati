// Generic arrow functions handed to map in their own body.
type Tr<T> = {
	value: T;
	children?: Tr<T>[];
};
const e1 = <T,>(t: Tr<T>): number => { const q = (t.children ?? []).map(e1); const z: string = q; return 1; };
const e2 = <T,>(t: Tr<T>): number => { const q = t.children!.map(e2); const z: string = q; return 1; };
const e3 = <T,>(t: Tr<T>): number => { const f: string = e3; return 1; };
const e4 = (t: Tr<string>): number => Math.max(0, ...(t.children ?? []).map(e4));
const e5 = <T,>(t: Tr<T>): number => Math.max(0, ...(t.children ?? []).map(e5));
const e6 = <T,>(t: Tr<T>): number => Math.max(...t.children!.map(e6));
const e7 = <T,>(t: Tr<T>): number => Math.max(0, ...t.children!.map(e7));
function e8<T>(t: Tr<T>): number { return Math.max(0, ...t.children!.map(e8)); }
