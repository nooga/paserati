// expect_compile_error: Type 'string' is not assignable to type 'number'
type ValueOf<O> = O extends Input<infer T> ? T : never;
interface Sub<T> { v: T }
type Input<T> = Sub<T> | Sub<never>;
declare const v: ValueOf<Sub<string>>;
const n: number = v;
