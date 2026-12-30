// R["key"] is unknown when the type argument has no such member.
interface RG { P?: unknown; Reply?: unknown }
type K<T> = T extends any ? keyof T : never;
type U<T> = [T] extends [undefined] ? unknown : T;
type Get<R extends RG> = R["Reply"];
type G2<R extends RG> = K<R["Reply"]> extends never ? "none" : R["Reply"];
type G3<R extends RG> = U<K<R["Reply"]> extends never ? { [k in keyof R["P"]]: 1 } extends infer Q ? Q[keyof Q] : unknown : R["Reply"]>;
const a: 1 = null! as Get<{ P: 1 }>;
const b: 1 = null! as G2<{ P: 1 }>;
const c: 1 = null! as G3<{ P: { x: 2 } }>;
const c1: 1 = null! as G3<{ }>;
const d: 1 = null! as Get<{ Reply: 5 }>;
const e: 1 = null! as G2<{ Reply: { q: 5 } }>;
interface Rp<R extends RG, T = G3<R>> { t: T; g: R["Reply"]; send(...a: unknown extends T ? [p?: T] : [p: T]): void }
declare const r: Rp<{ P: { x: 2 } }>, r2: Rp<{ P: {} }>, r3: Rp<{ Reply: { id: string } }>;
const f1: 1 = r.t, f2: 1 = r.g, f3: 1 = r2.t, f4: 1 = r3.t;
r2.send(); r2.send({ id: 5 }); r3.send(); r3.send({ id: 5 });
function fn<R extends RG>(r: R, k: R["Reply"]) { const z: 1 = k; return k; }
const g: 1 = fn({ P: 1 }, 2);
