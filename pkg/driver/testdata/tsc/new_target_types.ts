// The type of new.target.
class A {
	static create() { return 1; }
	x = 1;
	constructor(n: number) { const t = new.target; t.create().toFixed(); t.nope; new new.target(1).x; [1].map(() => new.target.name.trim()); if (new.target === A)
		throw 1; if (new.target !== undefined) {
		new.target.prototype.x.toFixed();
	} }
}
function F(n: number) { if (!new.target) {
	throw new Error("use new");
} const t = new.target; t.name.trim(); new.target.length; new.target === undefined; }
abstract class B {
	constructor() { if (new.target === B)
		throw new TypeError("abstract"); }
}
const C = class {
	constructor() { new.target.name; }
};
const D = class E {
	constructor() { new.target.name; new.target.nope; }
};
class G<T> {
	constructor(v: T) { new.target.name; }
}
const f2 = function () { new.target.name; };
class H extends B {
	constructor() { super(); Object.setPrototypeOf(this, new.target.prototype); }
}
