// expect: ok
function make() { function F() {} (F.prototype as any).x = 1; return F; }
const a: any = make(), b: any = make();
function buildReply(R: any) { function _Reply() {} Object.setPrototypeOf(_Reply.prototype, R.prototype); Object.setPrototypeOf(_Reply, R); return _Reply; }
function Reply() {}
const A: any = buildReply(Reply);
const B: any = buildReply(A);
const arrow = () => { function G() {} return G; };
const gen = () => function* () {};
const checks = [
  a !== b, a.prototype !== b.prototype,
  a.prototype.constructor === a, b.prototype.constructor === b,
  new a().x === 1, new b().x === 1,
  Object.getPrototypeOf(B.prototype) === A.prototype,
  new B() instanceof A, new B() instanceof Reply,
  arrow().prototype !== arrow().prototype,
  gen().prototype !== gen().prototype,
];
checks.every((x) => x) ? "ok" : JSON.stringify(checks);
