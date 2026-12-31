class P1 { v = 1; w = "" }
class P2 extends P1 { constructor(public v: string) { super() } }
class P3 extends P1 { constructor(public v: string) { super() } w = 1 }
interface I { v: number }
class P4 implements I { constructor(public v: string) { } }
class S4 implements Self { clone() { return this } }
