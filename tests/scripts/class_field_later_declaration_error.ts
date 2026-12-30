// expect_compile_error: Type 'number' is not assignable to type 'string'.
class Counter {
  count = start();
}
declare function start(): number;
const count: string = new Counter().count;
