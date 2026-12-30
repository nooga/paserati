// An interface declared outside generics mentions no type parameter but its
// own; one declared inside a generic function may.
interface Outer { v: string; next(): Outer }
type Wrap<T> = { [k in keyof T]: { key: k; value: T[k] } };
declare const w: Wrap<{ a: Outer; b: number }>;
const ok1: string = w.a.value.next().v;
const bad1: number = w.a.value.next().v;

function pair<T>(first: T) {
  interface Local { first: T; also: Local[] }
  const l: Local = { first, also: [] };
  return l;
}
const p = pair(1);
const ok2: number = p.first;
const bad2: string = p.first;
const ok3: number = p.also[0].first;
const bad3: string = p.also[0].first;

class Box<T> {
  make(t: T) {
    interface Inner { t: T }
    const i: Inner = { t };
    return i;
  }
}
const ok4: string = new Box<string>().make("").t;
const bad4: number = new Box<string>().make("").t;

interface Later { m(): Later; own: Wrap<Later>["own2"] | null; own2: boolean }
declare const later: Later;
const ok5: boolean = later.own!.value;
const bad5: string = later.own!.value;
