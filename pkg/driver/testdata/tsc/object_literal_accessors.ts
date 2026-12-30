// Accessors in object literals, alone and as an argument.
type Sh = Readonly<{ [k: string]: { t: any } }>;
declare function ob<T extends Sh>(t?: T): T;
const n = ob({ get next() { return n2; }, get p() { return { t: 1 }; }, set q(v: { t: string }) {} });
declare const n2: { t: number };
const a: string = n.next.t; // error
const b: 5 = n; // error
const c = { get x() { return 1; }, set x(v) {}, get y() { return 2; } };
const d: { x: string } = c; // error
c.y = 3; // error
