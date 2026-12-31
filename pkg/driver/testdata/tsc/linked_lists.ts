// Loops over linked lists.
class N<T> {
	next: N<T> | null = null;
	constructor(public value: T) { }
}
class L<T> {
	head: N<T> | null = null;
	tail: N<T> | null = null;
	rev() { let prev: N<T> | null = null, cur = this.head; while (cur) {
		const next: N<T> | null = cur.next;
		cur.next = prev;
		prev = cur;
		cur = next;
	} this.head = prev; }
	len() { let c = this.head, i = 0; while (c) {
		i++;
		c = c.next;
	} return i; }
}
function rev2(h: N<number> | null) { let cur = h; let prev: N<number> | null = null; while (cur) {
	const n: N<number> | null = cur.next;
	cur.next = prev;
	prev = cur;
	cur = n;
} return prev; }
