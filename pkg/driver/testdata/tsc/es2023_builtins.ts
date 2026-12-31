// The library of ES2019 to ES2025 in ordinary code.
interface User {
	id: number;
	name: string;
	role: "admin" | "user";
	tags: string[];
}
declare const users: User[];
declare const ro: readonly User[];
const byRole = Object.groupBy(users, u => u.role);
byRole.admin?.map(u => u.name);
byRole.user?.length;
const n1: null = byRole;
for (const [role, list] of Object.entries(byRole)) {
	role.trim();
	list.length;
}
const byFirst = Object.groupBy(users, ({ name }) => name[0]);
byFirst["a"]?.length;
const n2: null = byFirst;
const m = Map.groupBy(users, u => u.role);
m.get("admin")?.[0].name;
const n3: null = m;
Map.groupBy(new Set([1, 2]), (x, i) => x + i > 2);
Object.groupBy(new Set([1, 2]), x => (x > 1 ? "big" : "small")).big?.[0].toFixed();
Object.groupBy(users, u => u.id)[1]?.length;
const s = users.toSorted((a, b) => a.id - b.id);
s[0].name;
ro.toSorted((a, b) => a.name.localeCompare(b.name)).map(u => u.id);
ro.toReversed()[0].name;
ro.with(0, users[0]).length;
ro.toSpliced(0, 1, users[0])[0].id;
const last = users.findLast(u => u.role === "admin");
last?.name;
users.findLastIndex(u => u.id === 1).toFixed();
const n4: null = last;
const str = [1, "a", null, true].findLast((x): x is string => typeof x === "string");
str?.trim();
users.at(-1)?.name;
"abc".at(-1)?.toUpperCase();
"a-b".replaceAll("-", "_").trim();
"a".padStart(3).padEnd(4).trimEnd();
"x".isWellFormed();
"x".toWellFormed();
Object.hasOwn(users[0], "id");
Object.fromEntries(users.map(u => [u.id, u]));
const fe = Object.fromEntries(users.map(u => [u.name, u.id] as const));
fe["a"].toFixed();
Object.fromEntries(new Map([["a", 1]])).a.toFixed();
const { promise, resolve, reject } = Promise.withResolvers<number>();
resolve(1);
reject(new Error("x"));
promise.then(v => v.toFixed());
const n5: null = Promise.withResolvers<string>();
Promise.any([Promise.resolve(1), Promise.resolve("a")]).then(v => typeof v === "number" ? v.toFixed() : v.trim());
Promise.try(() => 1).then(x => x.toFixed());
Promise.try(async (a: number) => a + "x", 1).then(x => x.trim());
const flat = users.flatMap(u => u.tags);
flat[0].trim();
[[1], [2]].flat()[0].toFixed();
[1, [2, [3]]].flat(2);
users.flatMap(u => u.role === "admin" ? [u] : [])[0].name;
const e1 = new Error("a", { cause: new Error("b") });
if (e1.cause instanceof Error)
	e1.cause.message.trim();
new TypeError("x", { cause: 1 }).cause;
new AggregateError([new Error("a")], "m", { cause: 2 }).errors[0];
const opts: ErrorOptions = { cause: "x" };
class HttpError extends Error {
	readonly status: number;
	constructor(status: number, message?: string, options?: ErrorOptions) { super(message, options); this.status = status; this.name = "HttpError"; }
}
new HttpError(404, "x", opts).status.toFixed();
const it = [1, 2, 3].values().map(x => x * 2).filter(x => x > 2).take(1).toArray();
it[0].toFixed();
new Set([1]).values().some(x => x > 1);
new Map([["a", 1]]).entries().map(([k, v]) => k + v).toArray()[0].trim();
Iterator.from([1, 2]).drop(1).reduce((a, b) => a + b, 0).toFixed();
function* g() { yield 1; yield 2; }
g().map(x => x.toFixed()).toArray()[0].trim();
for (const x of g().filter(x => x > 1).flatMap(x => [x, "a"])) {
	typeof x === "string" ? x.trim() : x.toFixed();
}
g().find(x => x > 1)?.toFixed();
g().forEach(x => { x.toFixed(); });
Array.fromAsync([Promise.resolve(1)]).then(a => a[0].toFixed());
Array.fromAsync((async function* () { yield "a"; })(), x => x.length).then(a => a[0].toFixed());
Array.from({ length: 3 }, (_, i) => i * 2)[0].toFixed();
Array.from(new Set(["a"]))[0].trim();
Array.from("abc", c => c.trim());
Array.of(1, 2)[0].toFixed();
const re = /(?<y>\d+)-(?<m>\d+)/dgv;
for (const mm of "2020-01".matchAll(re)) {
	mm.groups?.y.trim();
	mm.index.toFixed();
	mm.indices?.[0]?.[0].toFixed();
}
RegExp.escape("a.b").trim();
re.hasIndices;
re.unicodeSets;
"a".match(/a/)?.index?.toFixed();
structuredClone(users)[0].name;
const wr = new WeakRef(users[0]);
wr.deref()?.name;
const fr = new FinalizationRegistry<string>(h => h.trim());
fr.register(users[0], "a", users[0]);
fr.unregister(users[0]);
const buf = new ArrayBuffer(8, { maxByteLength: 16 });
buf.resize(12);
buf.resizable;
buf.transfer().byteLength;
buf.slice(1).byteLength;
buf.slice().byteLength;
buf.detached;
new Uint8Array(buf).toSorted()[0].toFixed();
new Uint8Array([1]).with(0, 2).findLast(x => x > 1)?.toFixed();
