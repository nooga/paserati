// A module's top level has no arguments object
// no-typecheck
// expect: undefined undefined ReferenceError object object 2

function own() {
  return [typeof arguments, (() => typeof arguments)(), (() => arguments.length)()].join(" ");
}
let read;
try {
  read = arguments;
} catch (e) {
  read = e.name;
}
[typeof arguments, (() => typeof arguments)(), read, own(1, 2)].join(" ");
