// What an array pattern asks of an iterator: nothing after it is done, not the
// value of its last result, and to close when a default throws.
// expect: 1,undefined,d next,next|1,undefined, next,next|1 next,return|x:df next,return|x:df next,return|x:next next|x:prim next|5,5 next,next,next,return

let log: string[] = [];
const out: string[] = [];

function iter(values: any[], o: { bad?: boolean; prim?: boolean } = {}): any {
  let i = 0;
  return {
    [Symbol.iterator]() { return this; },
    next(): any {
      log.push("next");
      if (o.bad) throw new Error("next");
      if (o.prim) return 1;
      return i < values.length ? { value: values[i++], done: false } : { value: "last", done: true };
    },
    return() { log.push("return"); return {}; },
  };
}
function fail(): never { throw new Error("df"); }

function test(f: () => any[]) {
  log = [];
  let r: string;
  try {
    r = f().map(String).join();
  } catch (e: any) {
    r = "x:" + (e instanceof TypeError ? "prim" : e.message);
  }
  out.push(r + " " + log.join());
}

test(() => { const [a, b, c = "d"] = iter([1]); return [a, b, c]; });
test(() => { const [a, b, ...c] = iter([1]); return [a, b, c]; });
test(() => { const [a] = iter([1, 2]); return [a]; });
test(() => { const [a = fail()] = iter([undefined, 2]); return [a]; });
test(() => (([a = fail()]: any) => [a])(iter([undefined, 2])));
test(() => { const [...a] = iter([1], { bad: true }); return a; });
test(() => { const [a] = iter([1], { prim: true }); return [a]; });
test(() => { let a: any, b: any; [a, , b] = iter([5, 6, 5, 7]); return [a, b]; });
out.join("|");
