// expect_compile_error: Cannot find name 'Hidden'.
namespace M {
  class Hidden {}
}
namespace M {
  export class Derived extends Hidden {}
}
