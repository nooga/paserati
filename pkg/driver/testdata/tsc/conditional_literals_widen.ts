// Conditionals of literals in members and elements.
function s1(b: boolean) { if (b)
	return "a"; return "b"; }
const z1: 0 = s1(true);
const ar = () => "a";
const z2: 0 = ar();
const o = { st: "a", go() { this.st = "b"; } };
const ob = { x: Math.random() > 1 ? "a" : "b" };
ob.x = "c";
const z3: 0 = { x: Math.random() > 1 ? "a" : "b" };
class T {
	x = Math.random() > 1 ? "a" : "b";
}
const z4: 0 = new T().x;
const n = [Math.random() > 1 ? "a" : "b"];
n.push("c");
const ar2 = (b: boolean) => (b ? "a" : "b");
const z5: 0 = ar2(true);
const fn = function () { return "a"; };
const z6: 0 = fn();
