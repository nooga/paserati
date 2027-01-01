// What an annotated callback returns is checked.
declare const a: number[];
type Item = {
	id: number;
	kind: "a" | "b";
	tag?: string;
};
const r1: Item[] = a.map((x): Item => ({ id: x, kind: "a" }));
const q1: 0 = a.map((x): Item => ({ id: x, kind: "a" }));
a.map((x): Item => ({ id: x, kind: "c" }));
a.map((x): Item => ({ id: x, kind: "a", zz: 1 }));
a.map((x): number => "s");
a.map((x): Item => { return { id: "x", kind: "b" }; });
const q2: 0 = a.map(async (x): Promise<Item> => ({ id: x, kind: "a" }));
a.map(async (x): Promise<number> => "s");
const q3: 0 = a.reduce((m, x): Record<string, number> => ({ ...m, [x]: x }), {});
const q4: 0 = a.reduce((m, x): number => m + x, 0);
const q5: 0 = a.flatMap((x): number[] => []);
a.filter((x): x is 1 => x === 1)[0].toFixed();
const q6: 0 = a.filter((x): x is 1 => x === 1);
a.forEach((x): void => { x; });
a.map((x): void => { });
a.map((x): number => { });
const q7: 0 = a.map((x): number | undefined => undefined);
const q8: 0 = a.map((x): readonly [
	number,
	string
] => [x, "s"]);
setTimeout((): void => { }, 1);
Promise.resolve(1).then((x): string => "a").then(s => s.trim());
Promise.resolve(1).then((x): Promise<Item> => Promise.reject()).then(i => i.kind);
new Promise<number>((r): void => r(1));
a.map(<T,>(x: T): T => x);
a.map(<T,>(x: T): T[] => [x])[0].at(0)?.toFixed();
a.sort((x, y): number => x - y);
function g<T>(xs: T[], f: (x: T) => T): T { return xs.map((x): T => f(x))[0]; }
