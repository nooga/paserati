import x from "./fdef.mjs";
import { log, t } from "./log.mjs";
t("default function", () => x());
t("default function name", () => x.name);
