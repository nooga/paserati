declare const b: { x: number; lit: "a" }; let s = { ...b, n: 1 }; s.n = "x"; s.lit = "a";
type Act = { type: "set"; v: number } | { type: "clear" };
declare function dispatch(a: Act): void; declare function gen<T>(t: T): T; declare function lit<T extends string>(t: { k: T; x: number }): T;
const v = { v: 1 };
dispatch({ ...v, type: "set" }); dispatch({ type: "set", ...v }); const a: Act = { ...v, type: "set" }; const acts: Act[] = [{ ...v, type: "set" }, { type: "clear" }];
const r: () => Act = () => ({ ...v, type: "set" }); function mk(): Act { return { ...v, type: "set" }; }
const g: null = gen({ ...v, type: "set" }); const l: null = lit({ ...b, k: "z" }); const g2: Act = gen({ ...v, type: "set" });
const c = { ...v, type: "set" } as const; dispatch(c); const c2 = { ...v, type: "set" as const }; dispatch(c2); const c3 = { ...v, type: "set" }; dispatch(c3);
interface St { status: "idle" | "busy"; items: string[]; user?: { name: string } }
let st: St = { status: "idle", items: [] };
st = { ...st, status: "busy" }; st = { ...st, items: [...st.items, "a"], user: { ...st.user, name: "z" } };
const red = (s: St, a: Act): St => a.type === "set" ? { ...s, status: "busy", items: [String(a.v)] } : { ...s, status: "idle" };
const bad = (s: St): St => ({ ...s, status: 1 });
const next = { ...st, status: "busy" }; st = next;
const next2 = { ...st, status: "busy" as const }; st = next2;
function gs<T extends { status: "a" | "b" }>(t: T): T { return { ...t, status: "a" }; }
function gs2<T extends { status: "a" | "b" }>(t: T) { const q = { ...t, n: "k" }; const z: { n: "k" } = q; return q; }
