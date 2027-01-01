// Promises, arrays and maps of this.
class S {
	k = 1;
	p(): number { const q: 0 = Promise.resolve(this); return 1; }
	r() { return Promise.resolve(this); }
	async t() { return this; }
	u() { return Promise.all([this]); }
	async v() { const x = await this; const y: 0 = x; return x; }
	w() { return new Promise<this>(r => r(this)); }
	x() { return this.w().then(() => this); }
	y() { return Promise.resolve(1).then(() => this); }
}
const a = new S();
const z1: 0 = a.r();
const z2: 0 = a.t();
const z3: 0 = a.u();
const z4: 0 = a.v();
const z5: 0 = a.w();
const z6: 0 = a.x();
const z7: 0 = a.y();
async function f() { const b1: 0 = await a.r(); const b2: 0 = await a.t(); const b3: 0 = await a.u(); const b4: 0 = await a.v(); const b5: 0 = await a.w(); const b6: 0 = await a.x(); const b7: 0 = await a.y(); }
