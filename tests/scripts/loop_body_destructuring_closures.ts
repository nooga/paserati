// Each iteration has its own copy of the variables a let or const pattern in
// the loop body declares.
// expect: 1,2,3|3,2,1|0,1|10,11,20,30,31|1,2|1,2,3|2,2

const xs = [1, 2, 3];
const out: string[] = [];
const show = (fns: (() => unknown)[]) => out.push(fns.map((f) => f()).join());

function run() {
  let fns: (() => unknown)[] = [];
  for (const x of xs) { const { a } = { a: x }; fns.push(() => a); }
  show(fns);

  fns = [];
  for (const x of xs) { let [, ...rest] = [0, 4 - x]; fns.push(() => rest[0]); }
  show(fns);

  fns = [];
  let i = 0;
  do { const { n: { m = i } } = { n: {} as { m?: number } }; fns.push(() => m); } while (++i < 2);
  show(fns);

  fns = [];
  outer: for (const x of xs) {
    for (let j = 0; j < 2; j++) {
      const [q] = [x * 10 + j];
      fns.push(() => q);
      if (x === 2) continue outer;
    }
  }
  show(fns);

  fns = [];
  for (const k in { 1: 0, 2: 0 }) { switch (k) { default: { const [a] = [k]; fns.push(function () { return a; }); } } }
  show(fns);

  function* g() { for (const x of xs) { const [a] = [x]; yield () => a; } }
  show([...g()]);

  // var is one variable.
  fns = [];
  for (const x of [1, 2]) { var { v } = { v: x }; fns.push(() => v); }
  show(fns);
}
run();
out.join("|");
