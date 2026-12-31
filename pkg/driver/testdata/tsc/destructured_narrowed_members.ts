// Destructuring a reference whose members are narrowed.
type P = {
	user?: {
		name: string;
	};
	n: number | string;
};
function f(p: P) { if (p.user) {
	const { user } = p;
	user.name;
} if (typeof p.n === "number") {
	const { n } = p;
	n.toFixed();
	n.trim();
} if (!p.user)
	return; const { user: u, n } = p; u.name; n.toFixed(); }
class K {
	constructor(private o: P) { }
	m() { if (!this.o.user)
		return ""; const { user } = this.o; return user.name; }
}
function g({ user }: P) { user.name; }
