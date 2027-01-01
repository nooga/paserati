// Aliases of a function body that name ones declared below them.
export {};
function a() { type Pair = [
	Kind9,
	number
]; type Kind9 = "a" | "b"; const w: Pair = ["a", 1]; return w; }
function b() { type O = {
	k: Kind9;
}; type Kind9 = "a" | "b"; const w: O = { k: "a" }; return w; }
function c() { type O = Kind9[]; type Kind9 = "a" | "b"; const w: O = ["a"]; let z = w; z = ["b"]; return w; }
function d() { type O = (k: Kind9) => void; type Kind9 = {
	t: "a";
	n: number;
} | {
	t: "b";
	s: string;
}; const w: O = k => { if (k.t === "a")
	k.n;
else
	k.s; }; w({ t: "a", n: 1 }); return w; }
function e() { type O = {
	k: Kind9;
}; type Kind9 = [
	1 | 2,
	"x"
]; const w: O = { k: [1, "x"] }; return w; }
function f() { type O = {
	k: Kind9;
	m?: Cb;
}; type Cb = (n: number) => "q"; type Kind9 = "a" | "b"; const w = (o: O) => o; w({ k: "a", m: n => (n.toFixed(), "q") }); }
