// expect: 2|b|42|x|other
// A switch on typeof whose cases cover every member of the operand's type
// ends the function: no return is missing after it.
type Fn = (n: number) => string;
type Rec = { x: string };
function show(v: number | string | Fn | Rec): string {
  switch (typeof v) {
    case "number": return v.toString(2).length.toString();
    case "string": return v;
    case "function": return v(42);
    case "object": return v.x;
  }
}
function any8(v: unknown): string {
  switch (typeof v) {
    case "number": case "string": case "boolean": case "bigint":
    case "symbol": case "undefined": case "object": case "function":
      return "other";
  }
}
[show(3), show("b"), show(n => String(n)), show({ x: "x" }), any8(null)].join("|");
