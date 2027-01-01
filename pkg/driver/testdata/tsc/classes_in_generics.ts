function mk<T>() { return class { prop!: T }; }
const K = mk<string>();
const n: number = new K().prop;
declare function f0<T>(x: { new (): { prop: T } }): T;
const m0: number = f0(class { prop = "s" });
function foo<T>(x = class { prop!: T }): T { return undefined as any; }
const m1: number = foo(class { prop = "s" });
function foo2<T>(x = { prop: null as T }): T { return undefined as any; }
const m2: number = foo2({ prop: "s" });
function foo3<T>(x = class { static prop: T }): T { return undefined as any; }
const m3: number = foo3(class { static prop = "s" });
function goo<T>(y: T, x = class { prop!: T }): T { return y; }
const z = class { prop = "s" };
goo<string>("s", z);
goo<number>(1, class { prop = 1 });
function goo2<T>(y: T, x = class { prop!: T }): void { }
goo2("s", z);
function goo3<T>(y: T, x = class { prop!: T }): typeof y { return y }
goo3("s", z);
goo3("s", class { prop: "s" = "s" });
goo("s", class { prop: "s" = "s" });
