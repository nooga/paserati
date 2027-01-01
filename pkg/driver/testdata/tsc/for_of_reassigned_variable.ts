// A variable a for-of or for-in loop walks along a chain.
export {};
interface N {
	kids: Map<string, N>;
	v: number;
}
declare function use(n: N): void;
declare const root: N;
function a(p: string) { let n: N | undefined = root; for (const ch of p) {
	n = n?.kids.get(ch);
	if (!n)
		return;
} use(n); }
function b(p: string) { let n: N | undefined = root; for (const ch of p) {
	n = n.kids.get(ch);
	if (!n)
		return;
} use(n); }
function c(p: string) { let n: N | undefined = root; for (let i = 0; i < p.length; i++) {
	n = n.kids.get(p[i]);
	if (!n)
		return;
} use(n); }
function d(p: string[]) { let n: N | undefined = root; while (p.length) {
	n = n.kids.get(p.pop()!);
	if (!n)
		throw 1;
} use(n); }
function e(p: string) { let n: N | undefined = root; for (const ch of p) {
	n = n.kids.get(ch);
	if (!n)
		break;
} use(n); }
function f(p: string) { let n: N | undefined = root; for (const ch of p) { } use(n); }
function g(p: string) { let n: N | undefined = root; for (const ch of p) {
	n = n.kids.get(ch);
	if (!n)
		continue;
	n.v++;
} use(n); }
class T {
	root: N = root;
	*find(p: string): Generator<number> { let n: N | undefined = this.root; for (const ch of p) {
		n = n?.kids.get(ch);
		if (!n)
			return;
	} yield n.v; use(n); }
}
for (const ch in {}) { }
function h(p: string) { let n: N | null = root; for (const ch in { p }) {
	n = n.kids.get(ch) ?? null;
	if (n === null)
		return;
} use(n); }
