{ function h1<K extends string, V>(kv: [K, V]): Record<K, V> { return null!; } h1(["a", 1]).a.toFixed(); }
{ function h2<K extends string, V>(k: K, v: V): Record<K, V> { return null!; } h2("a", 1).a.toFixed(); }
{ function h3<K extends string, V>(k: K, v: V): { [P in K]: V } { return null!; } h3("a", 1).a.toFixed(); }
{ function h4<K extends string, V>(kv: [K, V]): K | V { return null!; } h4(["a", 1]); }
{ function h5<T>(k: T): Partial<T> { return null!; } h5({ a: 1 }).a?.toFixed(); }
{ function h6<V>(kv: [string, V]): Record<string, V> { return null!; } h6(["a", 1]).a.toFixed(); }
{ function h7<V>(kv: [string, V]): Array<V> { return null!; } h7(["a", 1])[0].toFixed(); }
{ function h8<K extends string, V>(kv: [K, V]): Record<K, V>; function h8(kv: any): any { return null!; } h8(["a", 1]).a.toFixed(); }
function h9<K extends string, V>(kv: [K, V]): Record<K, V> { return null!; } h9(["a", 1]).a.toFixed();
{ h9(["a", 1]).a.toFixed(); }
{ type Rec<K extends string, V> = { [P in K]: V }; function hb<K extends string, V>(kv: [K, V]): Rec<K, V> { return null!; } hb(["a", 1]).a.toFixed(); }
{ function h1<T>(t: T): T { return t; } h1(1).toFixed(); }
{ function h2<T>(t: T): T[] { return [t]; } h2(1)[0].toFixed(); }
{ function h3<T>(t: [T]): T { return t[0]; } h3([1]).toFixed(); }
{ function h4<T>(t: T[]): T { return t[0]; } h4([1]).toFixed(); }
{ function h5<T>(t: { a: T }): T { return t.a; } h5({ a: 1 }).toFixed(); }
{ function h6<K extends string, V>(kv: [K, V]): V { return kv[1]; } h6(["a", 1]).toFixed(); }
function outer() { function h7<T>(t: [T]): T { return t[0]; } h7([1]).toFixed(); }
{ const h8 = <T>(t: [T]): T => t[0]; h8([1]).toFixed(); }
{ function h9<T>(t: T, f: (t: T) => T): T { return f(t); } h9(1, n => n + 1).toFixed(); }
{ function ha<T>(fs: { run: (t: T) => void; v: T }[]): T { return fs[0].v; } ha([{ v: 1, run: n => { n.toFixed(); } }]).toFixed(); }
{ function hc<K extends string, V>(kv: [K, V]): Record<K, V> { return null!; } hc(["a", 1]).b; hc([1, 1]); }
