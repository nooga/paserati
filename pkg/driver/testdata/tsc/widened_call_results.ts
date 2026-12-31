// Which literal types a variable keeps from the call that initializes it.
namespace N1 {
	declare function id<T>(t: T): T;
	declare function pick<T>(a: T, b: T): T;
	declare function lit(): "a";
	declare function cs<const T>(t: T): T;
	declare function st<T extends string>(t: T): T;
	declare function box<T>(t: T): {
		v: T;
	};
	declare function un<T>(t: T): T | null;
	let a = id<"x">("x");
	let b = pick("x", "y");
	let c = lit();
	let d = cs("x");
	let e = st("x");
	let f = box("x");
	let g = box<"x">("x");
	let h = un("x");
	let i = un<"x">("x");
	let j = pick<"x" | "y">("x", "y");
	let k = pick(1, 2);
	let l = id(true);
	let m = id<boolean>(true);
	let n = id<true>(true);
	const a_: null = a;
	const b_: null = b;
	const c_: null = c;
	const d_: null = d;
	const e_: null = e;
	const f_: null = f;
	const g_: null = g;
	const h_: null = h;
	const i_: null = i;
	const j_: null = j;
	const k_: null = k;
	const l_: null = l;
	const m_: null = m;
	const n_: null = n;
	namespace N {
		export let p = pick("x", "y");
		export let q = id<"x">("x");
		export let r = pick(1, 2);
	}
	const p_: null = N.p;
	const q_: null = N.q;
	const r_: null = N.r;
	function F() {
		let p = pick("x", "y");
		let q = id<"x">("x");
		p = "z";
		q = "y";
		const [s] = [id<"x">("x")];
		let o = { a: id<"x">("x"), b: pick("x", "y"), c: st("x") };
		const o_: null = o;
		class C {
			a = id<"x">("x");
			b = pick("x", "y");
			c = st("x");
		}
		const c1: null = new C().a;
		const c2: null = new C().b;
		const c3: null = new C().c;
	}
}
namespace N2 {
	declare function cs<const T>(t: T): T;
	function c2<const T>(t: T): T { return t; }
	let d = cs("x");
	let e = c2("x");
	let f = cs(["a", 1]);
	let g = cs({ a: 1 });
	const d_: null = d;
	const e_: null = e;
	const f_: null = f;
	const g_: null = g;
}
