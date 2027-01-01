// Keys and paths picked by value type.
type Keys<T> = {
	[K in keyof T]: T[K] extends string ? K : never;
}[keyof T];
declare function byS<T, K extends Keys<T>>(o: T, k: K): {
	k: K;
};
declare const o: {
	a: string;
	b: number;
	c: string;
};
const z: 0 = byS(o, "a");
byS(o, "b");
type Dot<T, P extends string = ""> = {
	[K in keyof T & string]: T[K] extends object ? Dot<T[K], `${P}${K}.`> : `${P}${K}`;
}[keyof T & string];
declare function leaf<T, P extends Dot<T>>(o: T, p: P): P[];
const y: 0 = leaf({ x: { y: 1 }, z: "s" }, "x.y");
leaf({ x: { y: 1 } }, "x");
