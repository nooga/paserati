// A type argument is checked against a constraint that is an instance of the
// same generic and whose members mention `this`: by the variance written for
// the parameter, though the members alone would not relate. (After zod's
// ZodObject.merge.)
type Loose = { [k: string]: any };
interface Obj<
  /** @ts-ignore Cast variance */
  out S extends Loose = Loose> {
  shape: S;
  update: (shape: S) => void;
  strict(): this;
  refine(f: (self: this) => boolean): this;
  merge<U extends Obj>(other: U): Obj<S & U["shape"]>;
}
declare function obj<S extends Loose>(shape: S): Obj<S>;
declare function same<U extends Obj>(u: U): U;
declare function keys<U extends Obj>(u: U): keyof U["shape"];
const a = obj({ id: 1 });
const m = a.merge(obj({ name: "" }));
m.shape.id.toFixed();
m.shape.name.toFixed();
m.shape.nope;
same(a).shape.id.toFixed();
same(a).shape.nope;
const k: "name" = keys(a);
const all: "id" | "name" = keys(m);
same(1);
same({ shape: {} });
