// expect_compile_error: 'c.data' is possibly 'undefined'
interface Config<T> { headers?: T; data?: T }
interface Internal<T> extends Config<T> { headers: T }
function f(c: Internal<string>) {
  c.headers.length;
  return c.data.length;
}
f;
