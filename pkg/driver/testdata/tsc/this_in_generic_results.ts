declare class M<K> { constructor(p: readonly K[]); k: K }
declare function mk4<K>(p: readonly K[]): M<K>;
class Base {
	p5() { const q: 5 = new M([this]); const r: 5 = new Set([this]); const t: 5 = mk4([this]); return new M([this]); }
	p6() { return mk4([this]); }
	p7() { return new Set([this]); }
}
class Sub extends Base { extra = 1; }
const s = new Sub();
const a: 5 = s.p5(); const b: 5 = s.p6(); const c: 5 = s.p7();
