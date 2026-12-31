// OmitThisParameter and bind.
function hex(this: number, p: string) { return p + this.toString(16); }
type TP = ThisParameterType<typeof hex>;
const n: TP = 1;
type OT = OmitThisParameter<typeof hex>;
const f: OT = hex.bind(5);
f("a").trim();
type U = ThisParameterType<() => void>;
const u: U = { any: 1 };
const same: OmitThisParameter<(a: number) => string> = a => a.toFixed();
type Fn = (this: Date, a: number, b?: string) => boolean;
const g: OmitThisParameter<Fn> = (a, b) => a > 1 && b === "x";
const h: ThisParameterType<Fn> = new Date();
