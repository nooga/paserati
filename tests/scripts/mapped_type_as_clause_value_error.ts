// expect_compile_error: Type 'string' is not assignable to type 'number'
type Getters<T> = { [K in keyof T as `get${Capitalize<string & K>}`]: () => T[K] };
declare const g: Getters<{ name: string }>;
const n: number = g.getName();
