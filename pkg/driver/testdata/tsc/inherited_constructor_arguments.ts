// The arguments of a constructor inherited from a constructor value.
declare const Plain: {
	new (n: number): {
		n: number;
	};
};
class P2 extends Plain {
}
new P2("s");
new P2(1).n.toFixed();
function f() { const Q: {
	new (n: number): {
		n: number;
	};
} = Plain; class P3 extends Q {
} new P3("s"); }
class R1 {
	constructor(n: number) { }
}
const RR = R1;
class R2 extends RR {
}
new R2("s");
