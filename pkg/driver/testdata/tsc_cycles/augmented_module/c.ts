import "./b"; import { make, type Plain, K } from "./a";
const i = make(); i.db.nope; const p: Plain = { p: 1 }; new K().more.nope; i.hook(r => { r.user!.nope });
