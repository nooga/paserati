// Type arguments and `!` inside an optional chain: the chain still ends as one.
// expect: [null,[true,2],[true,3],true,null,null,null,[true,4],null,"1.00","q",true,null,"7.0",false]
const u: any = null; const w: any = { v(x: any) { return { k: x, self: this === w }; }, f: null, g: { h(x: any) { return [this === w.g, x]; } } };
const out = [u?.v!.k, w?.g!.h(2), w?.g.h!(3), w?.v!(1).self, w.f?.(1), u?.g!.h!(3), u?.[0]!.x, w?.["g"]!.h(4)];
interface T { v<A>(a: A): { k: A; self?: boolean } | undefined; n?: number } const t = null as T | null; const z = { v<A>(a: A) { return { k: a, self: this === z }; } } as T; const fn: undefined | (<A>(a: A) => A) = undefined as any; const id: undefined | (<A>(a: A) => A) = x => x;
out.push(t?.v<number>(1)!.k.toFixed(), z?.v<number>(1)!.k.toFixed(2), z?.v<string>("q")?.k.trim(), z?.v<number>(1)!.self, fn?.<number>(1), id?.<number>(7).toFixed(1), t?.n! < 3);
JSON.stringify(out);
