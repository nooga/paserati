// RegExp.prototype exec/test and the @@match/@@replace/@@search/@@split/
// @@matchAll protocol methods follow ECMA-262 22.2.6: lastIndex is an
// arbitrary value coerced with ToLength, a non-writable lastIndex throws,
// and flags/exec are read through ordinary [[Get]].
const out: string[] = [];

const y: any = /./y;
y.lastIndex = { valueOf() { return 1; } };
out.push(String(y[Symbol.match]("abc")));

const g = /a/g;
Object.defineProperty(g, "lastIndex", { writable: false });
try { g[Symbol.match]("b"); out.push("no throw"); } catch (e) { out.push((e as any).constructor.name); }

const flagsThrow: any = /./;
Object.defineProperty(flagsThrow, "global", { get() { throw new Error("global"); } });
try { flagsThrow[Symbol.replace]("a", "b"); } catch (e) { out.push((e as Error).message); }

const logged: any = new RegExp("b", "g");
const realExec = RegExp.prototype.exec;
logged.exec = function (s: string) { out.push("exec"); return realExec.call(this, s); };
out.push("abc".replace(logged, "X"));

out.push([..."a1b22".matchAll(/\d+/g)].map(m => m[0] + "@" + m.index).join(","));
out.push(String(new RegExp("").source) + " " + new RegExp("a/b").source + " " + new RegExp("\n").source);
out.push(String(RegExp.prototype.toString.call({ source: "s", flags: "f" })));
const like: any = { [Symbol.match]: true, source: "x+", flags: "g", constructor: RegExp };
out.push(String(RegExp(like) === like) + " " + String(new RegExp(like)));
out.push(String(/undefined/.test(undefined as any)));

out.join("|");
// expect: b|TypeError|global|exec|exec|aXc|1@1,22@3|(?:) a\/b \n|/s/f|true /x+/g|true
