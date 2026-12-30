import { make, type Req, type Plain, type Inst, type Fn, type UsesPlain, K } from "./a";
interface Early extends Plain { e: 1 }
declare const early: Early; const x0: string = early.extra; const x00: 1 = early.extra;
declare module "./a" {
  interface Req { user: { id: string } | null; peer: Req; plain: Plain }
  interface Inst<L> { db: Db<L>; }
  interface Plain { extra: string }
  interface K { more: Db<string> }
  interface Fresh { fr: Al }
  type Extra = { ex: Fresh };
}
interface Db<L> { find(l: L): string }
const i = make(); i.db.find(1); const s1: number = i.db.find(1); i.db.find("a");
i.hook(r => { const u: string = r.user!.id; const n: number = r.user!.id; r.user.id; r.peer.user!.nope; r.plain.extra.nope; });
i.hook(r => { r.me().user!.id.nope; }).db.nope;
declare const r: Req<string, 2>; const n1: number = r.user!.id; const n2: 3 = r.b; const n3: number = i.req.user;
const f: Fn = (r, p) => { const q: number = p.extra; r.user = { id: 5 }; };
declare const up: UsesPlain; const w: number = up.extra; const w2: 1 = up.u.user;
new K().more.find(1); new K().k.nope;
declare const fr: import("./a").Fresh; const w3: 2 = fr.fr.al; declare const ex: import("./a").Extra; const w4: 2 = ex.ex.fr.al;
