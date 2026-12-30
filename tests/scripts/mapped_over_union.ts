// expect: 1 x 2
// Partial<A | B> is Partial<A> | Partial<B>, and reads like any union.
interface A { type: 1; name: string }
interface B { type: 2; name: string; extra: number }
function type(value: Partial<A | B>): 1 | 2 | undefined {
  if (value.type !== undefined) {
    switch (value.type) {
      case 1: return value.type;
      case 2: return value.type;
      default: const none: never = value.type; return none;
    }
  }
  return value.type;
}
function label(value: Readonly<A | B>): string { return value.name; }
type(({ type: 1 })) + " " + label({ type: 1, name: "x" }) + " " + type({ type: 2, extra: 1 });
