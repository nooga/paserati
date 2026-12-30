// `out` and `in` are trusted when two instances are related, even where the
// members would say otherwise.
// expect: ok
interface Some { u: unknown }
interface Str extends Some { s: string }
interface Source<out T> { read: () => T }
interface Sink<in T> { write: (v: T) => void }
interface Cell<in out T> { value: T }

function check(a: Source<Str>, a2: Source<Some>, b: Sink<Some>, b2: Sink<Str>, c: Cell<Str>) {
  let x: Source<Some> = a;
  // @ts-expect-error
  let x2: Source<Str> = a2;
  let y: Sink<Str> = b;
  // @ts-expect-error
  let y2: Sink<Some> = b2;
  // @ts-expect-error
  let z: Cell<Some> = c;
}
"ok";
