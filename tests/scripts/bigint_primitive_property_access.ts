// skip-typecheck
// expect: undefined|undefined|undefined|function|1|false|true|TypeError|TypeError|TypeError|RangeError
function kind(f) { try { f(); return "none"; } catch (e) { return e.constructor.name; } }
const k = "foo";
const out = [
  String(42n[Symbol.iterator]),
  String((42n).foo),
  String(42n[k]),
  typeof 1n.toString,
  1n?.toString(),
  "foo" in Object(1n),
  "toString" in Object(1n),
  kind(() => { const [a] = 1n; }),
  kind(() => [...1n]),
  kind(() => { for (const x of 1n); }),
  kind(() => 1n[{ toString() { throw new RangeError("k"); } }]),
];
out.join("|");
