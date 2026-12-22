import { t } from "./log.mjs";
t("own let", () => x);
t("own assign", () => { x = 2 });
t("own op assign", () => { x += 2 });
t("own incr", () => { x++ });
t("own typeof", () => typeof x);
t("own class", () => K);
t("own class typeof", () => typeof K);
let x = 1;
class K {}
