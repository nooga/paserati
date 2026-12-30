// expect: cat x2 cat
// Enum members, numbers and unions in a template literal type give its
// texts; a template expression of constants is that literal.
enum Kind { cat = "cat", dog = "dog" }
enum Size { one = 1, two }
const kind: `${Kind}` = "cat";
const size: `x${Size}` = "x2";
const flag: `${boolean}-${1 | null}` = "true-null";
type Animal = { type: `${Kind.cat}`; meow: string } | { type: `${Kind.dog}`; bark: string };
function sound(animal: Animal): string {
  if (animal.type === `${Kind.cat}`) return animal.meow;
  return animal.bark;
}
function bark(animal: Animal): string {
  return animal.type === Kind.cat ? animal.meow : animal.bark;
}
const cat: "cat" = `${Kind.cat}`;
sound({ type: "cat", meow: kind }) + " " + size + " " + bark({ type: "dog", bark: cat });
