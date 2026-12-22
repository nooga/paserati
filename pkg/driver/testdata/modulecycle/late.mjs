// late2 runs before re2 and re2's source have been reached.
import "./late2.mjs";
import "./re2.mjs";
import { log } from "./log.mjs";
log("late");
