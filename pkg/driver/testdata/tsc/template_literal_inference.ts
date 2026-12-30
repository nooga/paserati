// Inferring from and to template literal types.
type S1<T> = T extends `${infer A}/${infer B}` ? [A, B] : never;
const c1: S1<"a/b/c"> = 5;
type S2<T> = T extends `${infer A}${infer B}` ? [A, B] : never;
const c2: S2<"abc"> = 5;
type S3<T> = T extends `x${infer A}` ? A : never;
const c3: S3<"xab" | "xq" | "zz"> = 5;
type P<T extends string> = T extends `${string}:${infer A}/${infer R}` ? A | P<R> : T extends `${string}:${infer A}` ? A : never;
const c4: P<"/u/:id/x/:name"> = 5;
declare function px<T extends string>(x: `${T}px`): T; const d1 = px("10px"); const d2: 5 = d1;
declare function pn<T extends number>(x: `${T}px`): T; const d3 = pn("10px"); const d4: "z" = d3; pn("axpx");
declare function pr<A extends string, B extends string>(x: `${A}:${B}`): [A, B]; const d5: 1 = pr("a:b:c");
type FD<C extends number> = `${C}` extends `${infer F extends 1|2}${number}` ? `${F}xx` : never;
type FE<C extends number> = FD<C>; const e1: FE<204> = 5; const e2: FE<404> = 5;
type Cam<S extends string> = S extends `${infer H}_${infer T}` ? `${H}${Capitalize<Cam<T>>}` : S; const e3: Cam<"a_bc_de"> = 5;
type Split<S extends string, D extends string> = S extends `${infer H}${D}${infer T}` ? [H, ...Split<T, D>] : [S]; const e4: Split<"a.b.c", "."> = 5;
type Tr<S extends string> = S extends ` ${infer R}` | `${infer R} ` ? Tr<R> : S; const e5: Tr<"  a "> = 5;
type V<T> = T extends `v${infer N extends number}.${string}` ? N : "no"; const e6: V<"v12.3"> = 0; const e7: V<"vx.3"> = 0; const e8: V<`v${number}.x`> = "q";
