// Ordinary [[Set]] skips the Proxy-on-the-prototype-chain walk until some
// plain object first gets a Proxy as its [[Prototype]]; after that, a new key
// reaches the proxy's set trap, by setPrototypeOf and by Object.create alike
// no-typecheck
// expect: 0,2,a|b,own

var before = {};
for (var i = 0; i < 100; i++) before["k" + i] = i;

var trapped = [];
var handler = { set(t, k, v, r) { trapped.push(k); return true; } };
var o = {};
Object.setPrototypeOf(o, new Proxy({}, handler));
o.a = 1;
var c = Object.create(new Proxy({}, handler));
c.b = 2;

var p = Object.create(new Proxy({}, handler));
Object.defineProperty(p, "own", { value: 0, writable: true });
p.own = 1;

[before.k0, trapped.length, trapped.join("|"), Object.keys(Object.getOwnPropertyDescriptors(p)).join("")].join(",");
