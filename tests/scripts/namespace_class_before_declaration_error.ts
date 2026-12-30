// expect_compile_error: Class 'Base' used before its declaration
// Knowing the class early does not make it usable early.
namespace N {
  export class Derived extends N.Base { b = 1; }
  export class Base { a = 1; }
}
1;
