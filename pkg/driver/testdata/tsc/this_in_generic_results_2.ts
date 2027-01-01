interface M<K> { k: K }
type N<K> = { k: K };
declare function mk4<K>(p: readonly K[]): M<K>;
declare function mk5<K>(p: readonly K[]): N<K>;
declare function mk6<K>(p: K): M<K>;
declare function mk7<K>(p: readonly K[]): K[];
class Base {
	a = 1;
	p1() { const t: 5 = mk4([this]); const u: 5 = mk5([this]); const v: 5 = mk6(this); const w: 5 = mk7([this]); const x: 5 = [this]; }
	q1() { return mk4([this]); }
	q2() { return mk5([this]); }
	q3() { return mk6(this); }
	q4() { return mk7([this]); }
}
class Sub extends Base { extra = 1; }
const s = new Sub();
const a: 5 = s.q1(); const b: 5 = s.q2(); const c: 5 = s.q3(); const d: 5 = s.q4();
