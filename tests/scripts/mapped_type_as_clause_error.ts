// expect_compile_error: Property 'name' does not exist on type
type Getters<T> = { [K in keyof T as `get${Capitalize<string & K>}`]: () => T[K] };
declare const g: Getters<{ name: string }>;
g.name;
