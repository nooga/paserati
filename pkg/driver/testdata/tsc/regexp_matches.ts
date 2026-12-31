// What match, exec, matchAll and replace give.
const s = "2020-01-02";
const m = s.match(/(\d+)-(\d+)/);
if (m) {
	const [, y, mo] = m;
	y.trim();
	mo.trim();
	m[1].trim();
	m.index?.toFixed();
	m.index.toFixed();
	m.groups?.y.trim();
	m.input?.trim();
	m.length;
	m.slice(1).map(Number)[0].toFixed();
	const n: null = m;
}
m[0];
m?.[1].trim();
(s.match(/x/g) || []).length;
(s.match(/x/g) ?? []).map(x => x.trim());
const all: string[] = s.match(/\d/g) || [];
const c = s.match(/x/)?.[0] ?? "d";
c.trim();
s.match(/x/)![0].trim();
const re = /a/g;
let e: RegExpExecArray | null;
while ((e = re.exec(s)) !== null) {
	e.index.toFixed();
	e[0].trim();
	e.foo;
}
const x = re.exec(s);
const n2: null = x;
if (!x)
	throw 1;
x.index.toFixed();
const { groups, index } = x;
index.toFixed();
groups.a;
groups?.a.trim();
let mm;
while ((mm = re.exec(s))) {
	mm[1].trim();
	mm.index.toFixed();
}
for (const m of s.matchAll(/(?<a>x)/g)) {
	m[0].trim();
	m.index.toFixed();
	m.groups?.a.trim();
	const [w, a] = m;
	w.trim();
	a.trim();
	const n: null = m;
}
const arr = [...s.matchAll(/x/g)].map(m => m[1]);
const n3: null = arr;
Array.from(s.matchAll(/x/g), m => m[0].trim())[0].trim();
s.matchAll("x");
const n4: null = s.matchAll(re);
s.replace(/a/g, x => x.trim());
s.replace(/a/g, (x, y, z) => x + y + z);
s.replace("a", () => 1);
s.replace(/a/, (_, a: string, b: string) => a.trim());
s.replaceAll("a", "b");
s.replace(1, "b");
s.replace(/a/g, m => ({ a: "1" })[m] ?? "");
s.replace(/a/g, (m) => { const n: null = m; return m; });
const f = (m: string) => m;
s.replace(/x/g, f);
s.replace(/a/g, "x").trim();
s.replace(/(a)(b)/, (match, ...groups) => groups.join("-"));
s.replace(/a/g, function (m: string, i: number) { return m + i; });
function tag(strs: TemplateStringsArray, ...v: unknown[]) { return strs.raw.join("") + strs.map(x => x.trim()).join() + strs.reduce((a, b) => a + b, "") + strs[0].trim(); }
tag `a${1}`;
function t2(strs: readonly string[], ...v: string[]) { return strs[0]; }
t2 `a${"x"}`;
function t3(strs: TemplateStringsArray) { strs.push("a"); for (const x of strs)
	x.trim(); const n: null = strs; }
String.raw `a`;
function parse(line: string): {
	k: string;
	v: string;
} | null { const m = /(\w+)=(\w+)/.exec(line); return m ? { k: m[1], v: m[2] } : null; }
function g(m: RegExpMatchArray) { return m[0]; }
g(/a/.exec("a")!);
g("a".match(/a/)!);
const str: string = new String("a").toString();
new String("x").length;
