// expect: string,undefined,3,true,6
// `as` binds looser than unary and arithmetic operators.
const a: any = 1, b: any = 2;
const t = typeof a + "" as string;
const kind = typeof String(a) as string;
const none = void a as undefined;
const sum = a + b as number;
const less = a < b as boolean;
const total = [1, 2, 3].reduce((x, y) => x + y, 0) as number;
[kind, String(none), sum, less, total].join(",");
