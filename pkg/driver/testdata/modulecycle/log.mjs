globalThis.lines ??= [];
export function log(line) { globalThis.lines.push(line) }
export function t(name, fn) { let r; try { r = String(fn()) } catch (e) { r = e.name + ": " + e.message } log(name + " => " + r) }
