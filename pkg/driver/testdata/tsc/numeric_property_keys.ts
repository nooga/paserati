// The keys of an object with number-like property names.
const k1: keyof { 200: string } = "q";
const k2: keyof { '2xx': string } = 5;
type A<Key> = Key extends 200 | 201 ? Key : "no"; const k3: A<keyof { 200: string }> = 7;
declare function pn<T extends number>(x: `${T}px`): T;
const d4: 5 = pn("axpx");
type SN<T extends string> = T extends `${infer N extends number}` ? N : never;
type SX<K> = K extends `${infer X extends 1 | 2}xx` ? SN<`${X}${0 | 1}`> : number; const k5: SX<"2xx"> = 7; const k6: SX<keyof { '2xx': string }> = 7;
const k7: SX<"3xx"> = "q";
interface R4 { 200: string; 404: { m: string } } 
type I1<R, C extends keyof R> = R[C]; const i1: I1<R4, 200> = 5; const i2: R4[404] = 5; const i3: R4["404"] = 1;
declare const r: R4; r[200].length; r["200"].length; r[201];
const k8: keyof R4 = 201; const k9: keyof R4 = "200";
type PM = { [K in keyof R4]: K }; const pm: PM = { 200: 200, 404: "404" };
