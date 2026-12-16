// skip-typecheck
// expect: 1,5,true
const sym = Symbol("s");
const o = {};
Object.defineProperties(o, { [sym]: { value: 1 } });
const c = Object.create(null, { [sym]: { value: 5, enumerable: true } });
[o[sym], c[sym], Object.getOwnPropertyDescriptor(c, sym).enumerable].join();
