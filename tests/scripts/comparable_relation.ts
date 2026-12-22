// Comparison operators and type assertions relate their operands by
// comparability: looser than assignability, in either direction.
// expect: ok
type Guid = string & { $guid: any };
enum Color { Red = "red", Blue = "blue" }

function same<T, V extends T>(t: T, v: V): boolean {
  return t === v;
}

const id = "abc" as Guid;
const color = Color.Red as Color;
const red: "red" = Color.Red;
const pair = [1, "a"] as [number, string];
const len = (s => s.length) as (x: string) => number;

if (id === "abc" && color === "red" && red === "red" && same(1, 1) && pair[1] === "a" && len("four") === 4) {
  "ok";
} else {
  "wrong";
}
