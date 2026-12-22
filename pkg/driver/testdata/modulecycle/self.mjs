import { x as X, f as F, default as d } from "./self.mjs";
import * as ns from "./self.mjs";
import { t } from "./log.mjs";
t("self x", () => X);
t("self default", () => d);
t("self f", () => F());
t("self ns", () => ns.x);
t("self for-in", () => { for (const k in ns) return k });
export let x = 1;
export function f() { return "f" }
export default 3;
t("self after", () => [X, ns.x, d, ns.default]);
t("self for-in after", () => { for (const k in ns) return k });
