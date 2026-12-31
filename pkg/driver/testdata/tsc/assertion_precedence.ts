// `as` and `satisfies` bind as `<` does: looser than unary operators and
// arithmetic, tighter than `==`.
export {};
const a = 1, b = 2, s = "x";
const v1 = void 0 as undefined;
const v2 = void 0 as any as string;
v2.trim();
const v3: "string" | "number" = typeof s as "string";
const v4 = !s as boolean;
const v5: number = -a as number;
const v6 = void 0 satisfies undefined;
const v7 = !a as string;

const x1: string = a + b as unknown as string;
const x2: number = a + b as number;
const x3 = a == b as unknown as number;
const x4: boolean = a < b as boolean;
const x5: string = a ?? s as any as string;
const x6 = a * b as string;
const x7 = a < b as string;
const x8: boolean = a == b as any as string;
const x9 = "k" in {} as boolean;
const y1 = `a${a as number}` as string;
const y2: string = a + b as number;
for (const k in {} as { q: 1 }) k.nope;
