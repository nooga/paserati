import "./late.mjs";
import { v, f, setV, value } from "./re2.mjs";
import * as ns from "./re2.mjs";
import { t } from "./log.mjs";
t("late early call", () => { setV(5); return [v, value()] });
