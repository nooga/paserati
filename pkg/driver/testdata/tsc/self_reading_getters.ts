// A getter of an object literal may return the variable the literal
// initializes: its type is worked out once the variable has one.
const a = { v: 1, get self() { return a; } };
a.self.self.v.toFixed();
a.self.self.v.nope;
const b = { v: 1, get self(): number { return b.v; } };
b.self.nope;
const c = { v: 1, get w() { return c.v; } };
c.w.nope;
let d = { get a() { return d; } };
d.a.a.nope;
var e = { get a() { return e; } };
e.a.a.nope;

// inside arrays and objects, and of an annotated variable
const k = { get a() { return [k]; } };
k.a[0].a[0].nope;
const l = { get a() { return { x: l, y: l.v }; }, v: 1 };
l.a.x.a.x.v.nope;
l.a.y.nope;
const t: { a: number } = { get a() { return t.a; } };
t.a.nope;

// two variables
const i = { get a() { return j; } };
const j = { get b() { return i; } };
i.a.b.a.nope;

// through a generic call
function id<T>(x: T): T { return x; }
const m = id({ get a() { return m; } });
m.a.a.nope;
const n = id({ get a() { return id(n); } });
n.a.a.nope;
const q = (() => { return { get a() { return q; } }; })();
q.a.nope;

// one getter reads another
const o = { get a() { return o.b + 1; }, get b() { return 1; } };
o.a.nope;

// in a function
function local() {
    const f = { get me() { return f; }, v: "" };
    f.me.me.v.toFixed();
    return f;
}
local().me.v.nope;
