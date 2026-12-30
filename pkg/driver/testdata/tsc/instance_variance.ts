// Instances of one generic are related by the variance of its parameters,
// measured or written (`in`, `out`), before their members are compared.
interface Some { u: unknown }
interface Str extends Some { s: string }

interface Get<T> { get: () => T }
interface Put<T> { put: (v: T) => void }
interface Both<T> { get: () => T; put: (v: T) => void }
interface Method<T> { put(v: T): void } // methods are bivariant
interface Unused<T> { n: number }
interface Next<T> { v: T; next(): Next<T[]> } // never repeats an instance

function check(
  getStr: Get<Str>, getSome: Get<Some>, putStr: Put<Str>, putSome: Put<Some>,
  bothStr: Both<Str>, methodSome: Method<Some>, methodStr: Method<Str>,
  unused: Unused<string>, nextStr: Next<Str>, nextSome: Next<Some>,
) {
  let g: Get<Some> = getStr;
  // error below
  let g2: Get<Str> = getSome;
  let p: Put<Str> = putSome;
  // error below
  let p2: Put<Some> = putStr;
  // error below
  let b: Both<Some> = bothStr;
  let m: Method<Some> = methodStr;
  let m2: Method<Str> = methodSome;
  let u: Unused<number> = unused;
  let n: Next<Some> = nextStr;
  // error below
  let n2: Next<Str> = nextSome;
}

// Conditional types relate when what they check does, either way round.
type Cond<T> = T extends string ? { c: T } : { d: T };
function conditional<T extends Some, U extends T>(a: Cond<T>, b: Cond<U>, k: keyof T) {
  let same: Cond<T> = a;
  // error below
  let other: number = b;
}
"ok";
