// Assertions from object.
function a1<T extends object>(r: Record<string, number>, n: number[], f: () => void, d: Date, e: {
	a: 1;
}, o: object, s: string, x: {}) { r as T; n as T; f as T; d as T; e as T; o as T; s as T; x as T; }
function a2(o: object, oo: object | undefined) { o as Record<string, number>; o as number[]; o as () => void; o as Date; o as {
	a: 1;
}; o as string; oo as {
	a: 1;
}; }
