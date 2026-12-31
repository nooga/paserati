// Consts that stand for compound conditions.
declare const o: {
	a: true;
	b: number;
} | {
	a: false;
	b: undefined;
};
declare const s: string | undefined;
declare const t: string | undefined;
{
	const ok = s && t;
	if (ok) {
		s.trim();
		t.trim();
	}
}
{
	const ok = s !== undefined && t !== undefined;
	if (ok) {
		s.trim();
		t.trim();
	}
	if (!ok) {
		throw 1;
	}
	s.trim();
}
{
	const { a, b } = o;
	const ok = a;
	if (ok)
		b.toFixed();
}
{
	const { a, b } = o;
	const ok = a && s;
	if (ok) {
		b.toFixed();
		s.trim();
	}
}
function f() { const { a, b } = o; const ok = a && s; if (!ok)
	return; b.toFixed(); s.trim(); }
const g = () => { const bad = !s; return bad ? "" : s.trim(); };
const h = () => { const good = !!s; return good && s.trim(); };
