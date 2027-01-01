const a = new Promise(r => r(1)); const a1: null = a;
const b: Promise<number> = new Promise(r => r("x"));
const c = new Promise<void>(r => setTimeout(r, 10)); c.then(x => { const y: null = x; });
const d = new Promise<void>((resolve, reject) => { resolve(); reject(); reject(new Error("x")); resolve(1); });
async function e(): Promise<string> { return new Promise((r, j) => { r("a"); r(1); }); }
function f(): Promise<{ id: number }> { return new Promise(r => { r({ id: 1 }); r({ id: "x" }); r(Promise.resolve({ id: 1 })); }); }
new Promise<number>(r => { setTimeout(() => r("x"), 1); setTimeout(r, 1, 5); });
let res!: (v: number) => void; const h = new Promise<number>(r => { res = r; }); let res2: (() => void) | undefined; new Promise<void>(r => (res2 = r)); let res3: (v: string) => void; new Promise<number>(r => { res3 = r; });
Promise.race([new Promise<never>((_, j) => setTimeout(() => j(new Error("t")), 1)), Promise.resolve(1)]).then(v => v.trim());
const sleep = (ms: number) => new Promise(r => setTimeout(r, ms)); sleep(1).then(() => 1); const sleep2 = (ms = 1) => new Promise<void>(resolve => { const t = setTimeout(() => { clearTimeout(t); resolve(); }, ms); });
const P = Promise; new P<number>(r => r(1)); function wrap<T>(f: (cb: (e: Error | null, v?: T) => void) => void) { return new Promise<T>((res, rej) => f((e, v) => e ? rej(e) : res(v))); } wrap<number>(cb => cb(null, 1)).then(n => n.trim());
function timeout<T>(p: Promise<T>, ms: number): Promise<T> { return Promise.race([p, new Promise<T>((_, rej) => { setTimeout(rej, ms); })]); }
const m = new Map<string, Promise<number>>(); m.set("a", new Promise(r => r(1))); m.set("a", new Promise(r => r("1"))); const u = new Promise(async (r) => { r(await fetch("x")); });
new Promise<number>(r => r(undefined)); new Promise<number | undefined>(r => r()); new Promise((r) => { r(undefined); r(); }); const arr: Promise<string>[] = [new Promise(r => r("a")), new Promise(r => r(1))];
