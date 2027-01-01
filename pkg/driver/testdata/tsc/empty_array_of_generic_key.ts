// acc[k] = [] for a generic key.
function f1<T, K extends PropertyKey>(acc: Partial<Record<K, T[]>>, k: K, x: T) { acc[k] = []; acc[k] ??= []; (acc[k] ??= [])!.push(x); acc[k]?.push(x); const z: 0 = acc[k]; }
function f2<T, K extends string>(acc: Record<K, T[]>, k: K, x: T) { acc[k] = []; acc[k] ??= []; acc[k].push(x); (acc[k] ||= []).push(x); acc[k] = [x]; }
function f3<T, K extends string>(acc: {
	[P in K]?: T[];
}, k: K, x: T) { acc[k] = []; (acc[k] ??= []).push(x); }
function f4<K extends string>(acc: Record<K, {
	n: number;
	s: string[];
}>, k: K) { acc[k] = { n: 1, s: [] }; acc[k].n++; acc[k] = { n: 1 }; }
function f5<K extends string>(acc: Record<K, Set<string>>, k: K) { acc[k] = new Set(); acc[k].add("x"); acc[k].add(1); }
