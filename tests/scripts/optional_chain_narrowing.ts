// A test on an optional chain narrows the receivers it goes through.
// expect: 2|circle|none
type Shape = { kind: "circle"; r: number } | { kind: "square"; side: number };
function size(s?: Shape): number {
  if (s?.kind === "circle") return s.r;
  if (s?.kind === "square") return s.side;
  return 0;
}
function kind(o: { shape?: Shape } | undefined) {
  if (o?.shape?.kind !== undefined) return o.shape.kind;
  return "none";
}
[size({ kind: "circle", r: 2 }), kind({ shape: { kind: "circle", r: 1 } }), kind(undefined)].join("|");
