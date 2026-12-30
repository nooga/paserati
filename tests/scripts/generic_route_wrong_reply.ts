// expect_compile_error: Argument of type 'string' is not assignable to parameter of type 'number'.
type SendArgs<T> = unknown extends T ? [payload?: T] : [payload: T];
interface Reply<T> { send(...args: SendArgs<T>): void }
declare const reply: Reply<number>;
reply.send("7");
