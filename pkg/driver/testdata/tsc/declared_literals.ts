// Declared literals do not widen, inferred ones do.
declare function id<S extends string>(s: S): S;
declare function bx<S extends string>(s: S): {
	b: S;
};
declare function cn<const T>(t: T): {
	b: T;
};
let a = id("x");
a = "y";
const o = { k: id("x") };
const p = { k: id("x") as string };
p.k = "y";
let b = bx("x").b;
b = "y";
const c = { q: bx("x").b };
let d = cn("x").b;
d = "y";
const arr = [id("x")];
arr.push("y");
let e = [bx("x").b];
declare function plain<T>(t: T): T;
let f = plain("x");
f = "y";
const g = { m: plain("x") };
g.m = "y";
function r() { return id("x"); }
let h = r();
h = "y";
let lit: "q" = "q";
let m = lit;
m = "r";
const kk = { lit, z: 1 };
const w: {
	lit: "q";
} = kk;
const arr2 = [lit];
arr2.push("r");
enum E {
	A,
	B
}
let en = E.A;
en = E.B;
const eo = { e: E.A };
eo.e = E.B;
let bo = true as true;
bo = false;
let u = null! as 1 | 2;
u = 3;
function dflt(x: "a" | "b" = "a") { let y = x; y = "b"; y = "c"; }
const tpl: `a${string}` = "ab";
let t2 = tpl;
t2 = "ac";
let num: 5 = 5;
let s5 = num + 1;
s5 = 9;
let inc = num;
for (let i: 0 | 1 = 0; i < 2; i++) { }
