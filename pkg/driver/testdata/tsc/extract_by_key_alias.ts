// Extract in an alias applied to a key.
type E = {
	t: "n";
	v: number;
} | {
	t: "s";
	w: string;
} | {
	t: "b";
	z: E;
};
type W<K extends E["t"]> = Extract<E, {
	t: K;
}>;
type W2<K extends "n" | "s" | "b"> = Extract<E, {
	t: K;
}>;
type X<T, U> = T extends U ? T : never;
type W3<K extends E["t"]> = X<E, {
	t: K;
}>;
function f<K extends E["t"]>(a: W<K>, b: W2<K>, c: W3<K>, d: Extract<E, {
	t: K;
}>) { const z1: 0 = a; const z2: 0 = b; const z3: 0 = c; const z4: 0 = d; }
const w1: 0 = null! as W<"n">;
const w2: 0 = null! as W2<"n">;
const w3: 0 = null! as W3<"n">;
type M1 = {
	[K in E["t"]]: Extract<E, {
		t: K;
	}>;
};
const m1: 0 = null! as M1["n"];
type M2 = {
	[K in E["t"]]: W<K>;
};
const m2: 0 = null! as M2["n"];
type M3 = {
	[K in "n" | "s" | "b"]: W<K>;
};
const m3: 0 = null! as M3["n"];
type M4 = {
	[K in E["t"]]: (e: W<K>) => void;
};
const m4: 0 = null! as M4["n"];
type M5<R> = {
	[K in E["t"]]: (e: W<K>) => R;
};
const m5: 0 = null! as M5<1>["n"];
type M6<R> = {
	[K in E["t"]]: (e: Extract<E, {
		t: K;
	}>) => R;
};
const m6: 0 = null! as M6<1>["n"];
