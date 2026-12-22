// expect: tag,3
// An interface named as lib.d.ts names a built-in's type (SymbolConstructor,
// Math) merges into the type of that global.
interface SymbolConstructor {
  tag: string;
}
interface Math {
  three(): number;
}
Object.defineProperty(Symbol, "tag", { value: "tag" });
Object.defineProperty(Math, "three", { value: () => 3 });
[Symbol.tag, Math.three()].join(",");
