export * from "./a.mjs";
export { a as reA, default as reD, f as reF } from "./a.mjs";
import { a } from "./a.mjs";
export { a as viaImport };
export * as whole from "./a.mjs";
