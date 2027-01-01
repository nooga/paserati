declare class M<K> { k: K }
declare function mk4<K>(p: readonly K[]): M<K>;
declare function mk5<K>(p: K): M<K>;
declare function mk6<K>(p: readonly K[]): { q: M<K> };
declare function mk7<K>(p: readonly K[]): M<K>[];
class Base {
	a = 1;
	q1() { return mk4([this]); }
	q2() { return mk5(this); }
	q3() { return mk6([this]); }
	q4() { return mk7([this]); }
	q5() { const t = mk5(this); return t; }
	q6() { const t = mk5(this); return t.k; }
	q7(): M<this> { return mk5(this); }
	q8() { return [mk5(this)]; }
}
class Sub extends Base { extra = 1; }
const s = new Sub();
s.q1().k.extra;
s.q2().k.extra;
s.q4()[0].k.extra;
s.q5().k.extra;
s.q6().extra;
s.q7().k.extra;
s.q8()[0].k.extra;
