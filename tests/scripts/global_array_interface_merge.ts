// expect: b,2,a|b

// A global `interface Array<T>` adds members to every array type.
interface Array<T> {
  lastItem(): T;
  size: number;
}
interface ReadonlyArray<T> {
  joined(): string;
}
Array.prototype.lastItem = function () {
  return this[this.length - 1];
};
Object.defineProperty(Array.prototype, "size", {
  get(this: string[]) {
    return this.length;
  },
});
(Array.prototype as any).joined = function () {
  return this.join("|");
};
const words = ["a", "b"];
const last: string = words.lastItem();
const frozen: readonly string[] = words;
const counted: { size: number; lastItem(): string } = words;
[last, counted.size, frozen.joined()].join(",");
