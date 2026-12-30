type Mask<K extends PropertyKey> = { [P in K]?: true };
type Flatten<T> = { [k in keyof T]: T[k] } & {};
interface Obj<Shape> {
  shape: Shape;
  omit<M extends Mask<keyof Shape>>(mask: M & Record<Exclude<keyof M, keyof Shape>, never>): Obj<Flatten<Omit<Shape, Extract<keyof Shape, keyof M>>>>;
  omit2<M extends Mask<keyof Shape>>(mask: M): Obj<Omit<Shape, Extract<keyof Shape, keyof M>>>;
  omit3<M extends Mask<keyof Shape>>(mask: M): Obj<Omit<Shape, keyof M>>;
}
declare const u: Obj<{ id: number; name: string; email: string }>;
const a = u.omit({ id: true });
const a1: { name: string; email: string } = a.shape;
const a2: typeof a.shape = { name: "", email: "" };
const a3: typeof a.shape = { name: "", email: "", id: 1 };
const b = u.omit2({ id: true });
const b2: typeof b.shape = { name: "", email: "" };
const b3: typeof b.shape = { name: "", email: "", id: 1 };
const c = u.omit3({ id: true });
const c2: typeof c.shape = { name: "", email: "" };
const c3: typeof c.shape = { name: "", email: "", id: 1 };
