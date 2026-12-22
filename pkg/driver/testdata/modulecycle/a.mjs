import { log } from "./log.mjs";
import "./b.mjs";
import "./tdz.mjs";
export const a = 1;
export let l = 2;
export var v = 3;
export function f() { return "f" }
export async function* g() {}
export class C {}
export default class D {}
const local = 5;
export { local as renamed };
export { a as "string name" };
log("done a");
