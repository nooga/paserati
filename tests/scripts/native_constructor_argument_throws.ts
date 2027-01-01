// An exception thrown while a native constructor converts an argument is the one caught (#817).
// The expected value is what Node prints.
// skip-typecheck
// expect: 6,through native 6,finally,6,through native 6,finally,6,through native 6,finally,6,through native 6,finally,6,through native 6,finally,6,through native 6,finally
const bad = { toString() { throw 6; } }, out = [];
const make = [() => new Headers([["a", bad]]), () => new Blob([], { type: bad }), () => new Blob(...[[], { type: bad }]),
  () => new (Blob.bind(null, [], { type: bad }))(), () => new (class extends Blob {})([], { type: bad }), () => Reflect.construct(Blob, [[], { type: bad }])];
for (const f of make) {
  try { f(); out.push("no"); } catch (e) { out.push(e); }
  try { [1].forEach(f); out.push("no"); } catch (e) { out.push("through native " + e); } finally { out.push("finally"); }
}
out.join();
