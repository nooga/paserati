// skip-typecheck
// #740: arrows, async functions and methods have no own "prototype".
const a = (x: any) => x;
async function af() {}
const o = { m() {}, *g() {} };
class K { m() {} }
function F() {}
const r = [
  typeof a.prototype, Object.getOwnPropertyNames(a).join(),
  typeof af.prototype, "prototype" in o.m, typeof K.prototype.m.prototype,
  typeof (async () => 1).prototype,
  typeof o.g.prototype, F.prototype.constructor === F,
];
JSON.stringify(r);
// expect: ["undefined","length,name","undefined",false,"undefined","undefined","object",true]
