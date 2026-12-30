// A callback's result infers the type parameter it returns: neither the
// parameter's constraint nor its default stands in for it.
// expect: 1,a
interface State { value: boolean }
interface Shape { kind: unknown }
function lazy<T extends Shape>(get: () => T): { value: T } { return { value: get() }; }
function list<T extends readonly unknown[]>(get: () => T): T { return get(); }
function select<T = State>(p: { pick?: (s: State) => T; use: (v: T) => void }): T {
  return p.pick!({ value: true });
}
function hook<T = { a: number }>(p: { cb: (x: T) => void }): void {}

const l = lazy(() => ({ kind: "k", size: 1 }));
const size: number = l.value.size;
// @ts-expect-error
const size2: string = l.value.size;
const items = list(() => [1, "a"]);
const item: string | number = items[0];
// @ts-expect-error
const item2: number = items[0];
const flags: boolean[] = select({ pick: (s) => { return [s.value]; }, use: ([first = false]) => {} });
// @ts-expect-error
const state: State = select({ pick: (s) => [s.value], use: () => {} });
hook({ cb: (x) => { x.a; } });
// A parameter nothing was inferred for takes its default.
// @ts-expect-error
hook({ cb: (x) => { x.b; } });
items.join(",");
