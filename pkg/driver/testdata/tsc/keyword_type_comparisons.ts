// `x as number < 2` compares: a keyword type takes no type arguments.
declare const x: unknown;
declare const n: number;
type Box<T> = {
	v: T;
};
const a = x as number < 2;
const b = x as number > 2;
const c = n satisfies number < 2;
const d = x as string < "a";
const e = x as bigint < 2n;
const f = (x as number) << 1;
const g = x as Box<number>;
const h = x as Box<Box<number>>;
const i = x as any < 2;
const j = x as number <= 2;
const k = x as number >= 2;
const l = x as number[] | undefined;
if (x as number < 2 && x as number > 1) { }
for (let q = 0; q as number < 3; q++) { }
const m = x as number < 2 ? "y" : "n";
const o: string = x as number < 2;
const r = x as number << 1;
const s = [x as number < 2, x as string > "a"];
