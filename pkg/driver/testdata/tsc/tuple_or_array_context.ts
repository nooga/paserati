type P = [number, number];
const f: readonly string[] | readonly [string, number] = ["a", 1]; const g: string[] | [string, number] | null = ["a", "b", "c"]; const h: P | string[] | "x" = ["a"]; const i: P | string[] = []; const j: P | string[] = [1]; const k: P | string[] = [1, "a"]; const l: P | P[] = [...[[1, 2] as P]];
declare function cls(x: string | string[] | [string, { a: "q" }]): void; cls(["a", "b"]); cls(["a", { a: "q" }]); cls(["a", { a: "z" }]); cls([]); let m: [string, number] | string[] = ["a", "b"]; m.foo; const n: null = (["a", "b"] satisfies [string, number] | string[]);
