// Inferring through a mapped type of objects with callbacks.
declare function s<T extends Record<string, string[]>>(o: { [K in keyof T]: { d: T[K] } }): T; const a: null = s({ a: { d: ["x"] } });
declare function s2<T extends { [k: string]: string[] }>(o: { [K in keyof T]: { d: T[K] } }): T; const b: null = s2({ a: { d: ["x"] } });
declare function s3<T>(o: { [K in keyof T]: { d: T[K] } }): T; const c: null = s3({ a: { d: ["x"] } });
type Keep<T extends string[]> = { [K in keyof T]: T[K] };
declare function s4<T extends Record<string, string[]>>(o: { [K in keyof T]: { d: Keep<T[K]> } }): T; const d: null = s4({ a: { d: ["x"] } });
declare function s5<T extends { a?: string[] }>(o: { [K in keyof T & "a"]: { d: T[K] } }): T; const e: null = s5({ a: { d: ["x"] } });
