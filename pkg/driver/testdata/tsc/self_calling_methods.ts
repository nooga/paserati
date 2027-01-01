const fn3 = (n: number) => { if (n) return 1; const r = fn3; return fn3(n); };
const fn7 = (n: number) => { if (n) return 1; return fn7(n); };
const h: {z: 1} = fn7(1);
class K { m(n: number) { if (n) return 1; return this.m(n); } }
const hh: {z: 1} = new K().m(1);
