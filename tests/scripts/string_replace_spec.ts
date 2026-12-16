// String.prototype.replace/replaceAll follow the spec: a non-callable
// replacement is stringified once, $-patterns are expanded, a search value
// with Symbol.replace is delegated to, and replaceAll rejects a non-global
// RegExp.
const out: string[] = [];
out.push("a.b.c".replaceAll(".", "$&$&"));
out.push("xyz".replace("y", "[$`|$']"));
out.push("aaa".replace("a", (m: string, i: number) => `${m}${i}`));
const searcher: any = { [Symbol.replace]: (s: string, r: any) => `R(${s},${r})` };
out.push("abc".replace(searcher, "z"));
try { "a".replaceAll(/a/ as any, "b"); out.push("no"); } catch (e) { out.push((e as Error).name); }
out.push("\u{1F600}x".replaceAll("", "-").length + "");
out.join("|");

// expect: a..b..c|x[x|z]z|a0aa|R(abc,z)|TypeError|7
