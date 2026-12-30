// expect_compile_error: Property 'C' does not exist on type 'typeof Host'.
declare enum Host {
  A,
  B,
}
const h = Host.C;
