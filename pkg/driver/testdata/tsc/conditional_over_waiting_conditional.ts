// A conditional that checks against one still waiting for keyof R["key"].
interface Route { Params?: unknown; Reply?: unknown }
type P1<R extends Route> = keyof R["Reply"] extends never ? unknown : R["Reply"][keyof R["Reply"]];
type P2<R extends Route> = keyof R["Reply"] extends never ? "none" : "some";
type SA<T> = unknown extends T ? [payload?: T] : [payload: T];
const a: 1 = null! as P1<Route>; const b: 1 = null! as P2<Route>; const c: 1 = null! as P1<{ Reply: { 1: 5 } }>;
const d: 1 = null! as SA<P1<Route>>; const e: 1 = null! as SA<unknown>;
interface R1<R extends Route = Route> { t: P1<R>; s: SA<P1<R>>; f(...a: SA<P1<R>>): void }
declare const r: R1; const f: 1 = r.t; const g: 1 = r.s; r.f(); const h: 1 = r.f;
declare const q: R1<{ Reply: { 1: 5 } }>; const i: 1 = q.t; const j: 1 = q.s; q.f(); const k: 1 = q.f;
declare const q2: R1<{ Params: 1 }>; const i2: 1 = q2.t; const j2: 1 = q2.s; q2.f(); const k2: 1 = q2.f;
