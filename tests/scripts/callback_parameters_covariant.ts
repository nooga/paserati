// A callback's parameters are output positions of the method it is passed to.
// expect: ok
interface Some { u: unknown }
interface Str extends Some { s: string }
interface Each<T> { each(cb: (item: T) => void): void }
interface First<T> { first(cb: (item: T) => boolean): T }

function check(str: Each<Str>, some: First<Some>) {
  const a: Each<Some> = str;
  // FIXME: tsc rejects `const b: Each<Str>` for an Each<Some>, too.
  // @ts-expect-error
  const c: First<Str> = some;
}
"ok";
