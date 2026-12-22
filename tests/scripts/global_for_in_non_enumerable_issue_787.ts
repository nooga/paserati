// expect: false false true false
// no-typecheck
// for...in over globalThis lists only enumerable properties (#787).
const run: (src: string) => any = eval;
Object.defineProperty(globalThis, "yy787", { value: 1, configurable: true, writable: true, enumerable: false });
run("yy787");
run("var hidden787 = 1; var shown787 = 1");
Object.defineProperty(globalThis, "hidden787", { enumerable: false });
const names: string[] = [];
for (const k in globalThis) names.push(k);
["yy787", "hidden787", "shown787", "names"].map((n) => names.includes(n)).join(" ");
