// expect: 3:x:7:9

// A field initializer runs when an instance is made, so it may use functions
// and variables declared below the class.
class Counter {
  count = start();
  label = prefix;
}
function start(): number {
  return 3;
}
let prefix: string = "x";

namespace Shapes {
  let own = 7;
  export class Box {
    size = own;
    edge = side();
  }
  function side(): number {
    return 9;
  }
}

const counter = new Counter();
const count: number = counter.count;
const label: string = counter.label;
const box = new Shapes.Box();
[count, label, box.size, box.edge].join(":");
