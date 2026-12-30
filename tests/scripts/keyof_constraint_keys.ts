// The keys of a type parameter's constraint are keys of the type parameter.
// expect: 3
interface Sized {
  size: number;
}
function sizeOf<T extends Sized>(t: T): number {
  const key: keyof T & string = "size";
  const same: keyof T = "size";
  return t[key] === t[same] ? t.size : 0;
}
sizeOf({ size: 3, name: "x" });
