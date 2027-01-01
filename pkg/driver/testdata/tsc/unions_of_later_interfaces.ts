// A union of interfaces declared below it keeps all of them.
export {};
type P0 = A0 | B0;
interface A0 {
	(x: 1): any;
}
interface B0 {
	(x: 2): any;
}
declare const p0: P0;
const z0: 0 = p0;
type P2 = A2 | B2;
interface A2 {
	a: 1;
}
interface B2 {
	a: 2;
}
declare const p2: P2;
const z2: 0 = p2;
p2.a;
type NA = D | P;
interface NB {
	type: NA["type"];
}
interface D extends NB {
	type: "d";
	a: string[];
}
interface P extends NB {
	type: "p";
	e: string[];
}
declare let n: NA;
if (n.type === "d")
	n.a.slice();
else
	n.e.slice();
declare const nb: NB;
const z: 0 = nb.type;
if (nb.type === "x") { }
interface Bad extends NB {
	type: "q";
}
