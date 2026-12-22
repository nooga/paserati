import { t } from "./log.mjs";
export var v;
export function setV(x) { v = x }
export function value() { return v }
export function f() {}
t("late kept", () => v);
