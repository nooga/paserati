// expect_compile_error: Expected 1 arguments, but got 0.
type SendArgs<T> = unknown extends T ? [payload?: T] : [payload: T];
interface Reply<T> { send(...args: SendArgs<T>): void }
declare const reply: Reply<number>;
reply.send();
