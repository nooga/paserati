// undefined for the optional parameter of an overload, in super().
class A {
	constructor(a?: string, b?: number) { }
}
class B extends A {
	constructor(m?: string) { super(m, undefined); }
}
class E1 extends Error {
	constructor(m?: string) { super(m); }
}
class E2 extends Error {
	constructor(m?: string, o?: ErrorOptions) { super(m, o); }
}
class E3 extends TypeError {
	constructor(m?: string, o?: ErrorOptions) { super(m, o); super(1); }
}
declare const C: {
	new (a?: string, b?: number): {
		x: number;
	};
	new (a?: string): {
		x: number;
	};
};
class D extends C {
	constructor(m?: string) { super(m, 1); }
}
class F extends C {
	constructor(m?: string) { super(m); this.x; }
}
