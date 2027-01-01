// A string enum's member is told apart by its value.
export {};
enum E {
	P = "P",
	D = "D"
}
interface D {
	type: E.D;
	a: string[];
}
interface P {
	type: E.P;
	e: string[];
}
type N = D | P;
declare let n: N;
if (n.type === "D")
	n.a;
else
	n.e;
if (n.type === E.P)
	n.e;
switch (n.type) {
	case "P":
		n.e;
		break;
	default: n.a;
}
if (n.type === "Z")
	n;
enum F {
	A,
	B
}
interface FA {
	t: F.A;
	a: 1;
}
interface FB {
	t: F.B;
	b: 1;
}
declare let f: FA | FB;
if (f.t === 0)
	f.a;
else
	f.b;
