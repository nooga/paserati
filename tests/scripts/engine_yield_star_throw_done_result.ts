// skip-typecheck
// expect: 2222,3333
const quickIter = {};
let exprValue, throwReceived;
quickIter[Symbol.iterator] = function () {
  return {
    next() { return { done: false }; },
    throw(x) { throwReceived = x; return { done: true, value: 3333 }; },
  };
};
function* g() { exprValue = yield* quickIter; }
const iter = g();
iter.next();
iter.throw(2222);
[throwReceived, exprValue].join();
