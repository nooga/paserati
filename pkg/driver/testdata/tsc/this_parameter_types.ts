// ThisParameterType and OmitThisParameter, the library's and handwritten ones.
type TP<T> = T extends (this: infer U, ...args: never) => any ? U : unknown;
declare function hex(this: number, p: string): string;
const a: null = null! as TP<typeof hex>;
const b: null = null! as TP<() => void>;
type OT<T> = unknown extends TP<T> ? T : T extends (...args: infer A) => infer R ? (...args: A) => R : T;
const c: null = null! as OT<typeof hex>;
const d: null = null! as OmitThisParameter<typeof hex>;
const e: null = null! as ThisParameterType<typeof hex>;
type NoThis<T> = T extends (this: infer U) => any ? U : 0;
const f: null = null! as NoThis<(this: {
	a: 1;
}) => void>;
const g: null = null! as NoThis<(x: number) => void>;
class K {
	n = 1;
	m(this: K, x: string) { return this.n + x; }
}
const h: null = null! as ThisParameterType<K["m"]>;
const i: null = null! as OmitThisParameter<K["m"]>;
const bound = K.prototype.m.bind(new K());
bound("x").trim();
bound(1);
function wrap<F extends (this: any, ...a: any[]) => any>(fn: F): OmitThisParameter<F> { return fn.bind(null as any) as OmitThisParameter<F>; }
wrap(hex)("a").toFixed();
wrap((x: number) => x)(1).toFixed();
const j = hex.call(1, "a");
hex.apply(2, ["b"]).trim();
hex.call("a", "a");
const k: null = hex.bind(1);
hex("a");
const l = hex.bind("a");
