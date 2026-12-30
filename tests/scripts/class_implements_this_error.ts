// A class implements a member returning `this` with its own `this`, which a
// subclass narrows; returning the class is not enough.
// expect_compile_error: Property 'next' in type 'Bad' is not assignable to the same property in base type 'Chain'.
interface Chain {
  next(): this;
}
class Good implements Chain {
  next(): this {
    return this;
  }
}
class Bad implements Chain {
  next(): Bad {
    return this;
  }
}
