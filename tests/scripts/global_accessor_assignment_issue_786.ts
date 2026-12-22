// expect: 5,6,7,x8|1|g|TypeError|1
// no-typecheck
// Assigning to a global by identifier runs the setter of an accessor on
// globalThis, and reads keep running the getter (#786).
const calls: any[] = [];
const run: (src: string) => any = eval;
const g = globalThis as any;
Object.defineProperty(globalThis, "ab786", { get: () => 1, set: (v) => { calls.push(v); }, configurable: true });
run("ab786 = 5");
g.ab786 = 6;
run("(function () { 'use strict'; ab786 = 7; })()");
// A var turned into an accessor behaves the same.
run("var v786 = 1");
Object.defineProperty(globalThis, "v786", { get: () => "g", set: (v) => { calls.push("x" + v); }, configurable: true });
run("v786 = 8");
// No setter: strict code throws, sloppy code ignores the assignment.
Object.defineProperty(globalThis, "ro786", { get: () => 1, configurable: true });
let strict = "none";
try { run("(function () { 'use strict'; ro786 = 2; })()"); } catch (e: any) { strict = e.name; }
run("ro786 = 3");
[calls.join(), run("ab786"), run("v786"), strict, run("ro786")].join("|");
