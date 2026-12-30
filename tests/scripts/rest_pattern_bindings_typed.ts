// expect: 6,b,2,4,3

// The names a destructured rest parameter binds have the types the pattern
// takes out of the parameter's type, in declarations and arrow functions.
function f(...[a, b]: [number, string]): string {
  const n: number = a;
  const s: string = b;
  return n + "," + s;
}
const g = (...{ length }: string[]): number => length;
const h: (...args: [boolean, number]) => number = (...[flag, n]) => (flag ? n : 0);
const k = (x: number, ...[y = 2]: number[]) => {
  return x + y;
};

f(6, "b") + "," + g("x", "y") + "," + h(true, 4) + "," + k(1);
