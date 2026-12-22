import x from "./expr.mjs";
import * as n from "./expr.mjs";
import { log, t } from "./log.mjs";
t("default expr", () => x);
t("default expr ns", () => n.default);
