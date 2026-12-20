// instanceof skips the @@hasInstance lookup only for a script function with no
// own @@hasInstance whose [[Prototype]] is Function.prototype; every other
// shape still finds and calls a custom handler
// no-typecheck
// expect: true,false,true,true,true,false,true,true

function F() {}
var plain = new F() instanceof F;
var plainNo = {} instanceof F;

function G() {}
Object.defineProperty(G, Symbol.hasInstance, { value: () => true });
var own = {} instanceof G;

function H() {}
Object.setPrototypeOf(H, { [Symbol.hasInstance]: () => true });
var inherited = {} instanceof H;

function make() { return function () {}; }
var a = make(), b = make();
Object.defineProperty(a, Symbol.hasInstance, { value: () => true });
var perClosure = {} instanceof a;
var sibling = {} instanceof b;

class Base { static [Symbol.hasInstance]() { return true; } }
class Derived extends Base {}
var viaClass = 1 instanceof Derived;

function I() {}
Object.defineProperty(I, Symbol.hasInstance, { get() { return () => true; } });
var accessor = {} instanceof I;

[plain, plainNo, own, inherited, perClosure, sibling, viaClass, accessor].join(",");
