// Types that read members of themselves.
export {};
class L1<T> {
	private head: {
		v: T;
		next: L1<T>["head"];
	} | null = null;
	f() { const n = this.head?.next; if (n) {
		n.v;
		n.next?.next;
	} }
}
class L2 {
	head: {
		v: number;
		next: L2["head"];
	} | null = null;
	f() { this.head = { v: 1, next: this.head }; const n = this.head.next; n?.v.toFixed(); n?.zzz; }
}
interface N1 {
	h: {
		next: N1["h"];
		v: number;
	} | null;
}
declare const n1: N1;
n1.h?.next?.next?.v.toFixed();
n1.h?.next?.next?.v.trim();
type N2 = {
	h: {
		next: N2["h"];
		v: number;
	} | null;
};
declare const n2: N2;
n2.h?.next?.next?.v.toFixed();
const n3: N2 = { h: { v: 1, next: { v: 2, next: null } } };
const n4: N2 = { h: { v: 1, next: { v: "", next: null } } };
