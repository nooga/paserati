// Variance of properties, methods and conditional members.
type Has = { _z: { output: any } };
type output<T> = T extends { _z: { output: any } } ? T["_z"]["output"] : unknown;
interface Some { _z: { output: unknown } }
interface Str { _z: { output: string } }
interface Prop<A> { t: (value: output<A>) => void }
interface Opt<A> { t?: (value: output<A>) => void }
interface PropC<A extends Some> { t: (value: output<A>) => void }
interface PropIn<A extends Some> { in: A; t: (value: output<A>) => void }
interface PropI<A extends Some> { t: (value: A["_z"]["output"]) => void }
interface Bare<A> { t: (value: A) => void }
interface Ret<A> { t: () => output<A> }
type P1 = output<Str>;
function f(a: Prop<Str>, b: PropC<Str>, c: PropI<Str>, d: Bare<string>, e: Opt<Str>, g: PropIn<Str>, h: Ret<Some>) {
  const a1: Prop<Some> = a;
  const b1: PropC<Some> = b;
  const c1: PropI<Some> = c;
  const d1: Bare<unknown> = d;
  const e1: Opt<Some> = e;
  const g1: PropIn<Some> = g;
  const h1: Ret<Str> = h;
}
function rev(a: Prop<Some>, b: PropC<Some>, c: PropI<Some>, g: PropIn<Some>, h: Ret<Str>) {
  const a1: Prop<Str> = a;
  const b1: PropC<Str> = b;
  const c1: PropI<Str> = c;
  const g1: PropIn<Str> = g;
  const h1: Ret<Some> = h;
}
