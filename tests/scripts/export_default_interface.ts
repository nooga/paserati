// expect: 3
// `export default interface` declares a type only; it exports nothing at runtime.
export default interface Shape {
  w: number;
  h: number;
}
const s: Shape = { w: 1, h: 2 };
s.w + s.h;
