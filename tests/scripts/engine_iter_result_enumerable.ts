// skip-typecheck
// expect: {"value":"a","done":false}|{"value":5,"done":true}|{"value":1,"done":false}|value,done
const rs = new ReadableStream({ start(c) { c.enqueue("a"); c.close(); } });
const r = await rs.getReader().read();
function* g() {}
[
  JSON.stringify(r),
  JSON.stringify(g().return(5)),
  JSON.stringify([1].values().next()),
  Object.keys(new Float32Array([1])[Symbol.iterator]().next()).join(),
].join("|");
