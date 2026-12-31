import Container from "./container"; export default class Rule extends Container { sel = "a" } declare const u: Rule; u.nope; u.sel.toFixed(); u.id.trim(); u.first!.nope; u.parent!.nope;
