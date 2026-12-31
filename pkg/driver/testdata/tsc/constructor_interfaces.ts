// StringConstructor and the like.
type Prim = StringConstructor | NumberConstructor | BooleanConstructor;
function cast(t: Prim, v: unknown) { return t(v); }
const x = cast(Number, "1");
const n: null = x;
const m: Record<string, Prim> = { a: String, b: Number, c: Boolean };
m.a("x");
m.d = Date;
interface MyErr extends ErrorConstructor {
	extra: 1;
}
declare const M: MyErr;
new M("a").message.trim();
M.extra;
const dc: DateConstructor = Date;
new dc().getTime();
dc.now().toFixed();
const n1: null = dc;
const p: PromiseConstructor = Promise;
p.all([1]).then(x => x[0].toFixed());
const u: Uint8ArrayConstructor = Uint8Array;
new u(3).length;
const a: ArrayConstructor = Array;
a.isArray(1);
const o: ObjectConstructor = Object;
o.keys({});
class Impl {
	constructor(private P: PromiseConstructor = Promise) { }
	go() { return this.P.resolve(1); }
}
const r: RegExpConstructor = RegExp;
new r("a").test("b");
const mm: MapConstructor = Map;
new mm<string, number>().get("a");
const ss: SymbolConstructor = Symbol;
ss.iterator;
