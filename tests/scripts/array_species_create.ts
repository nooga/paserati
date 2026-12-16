// concat/filter/map/slice/splice/flat/flatMap build their result through
// ArraySpeciesCreate and fill it with CreateDataPropertyOrThrow.
const out: any[] = [];
class S extends Array {}
const s: any = new S(1, 2, 3);
out.push(s.map((x: any) => x) instanceof S, s.filter((x: any) => x > 1) instanceof S,
  s.slice(1) instanceof S, s.concat([4]) instanceof S, s.flat() instanceof S);

const a: any = [1, 2];
a.constructor = {};
a.constructor[Symbol.species] = function (this: any, n: any) { this.n = n; };
const r = a.map((x: any) => x * 2);
out.push(r.n, r[0], r[1]);

const b: any = [1];
b.constructor = {};
b.constructor[Symbol.species] = function () { return Object.preventExtensions({}); };
try { b.filter(() => true); out.push("no throw"); } catch (e) { out.push((e as any).constructor.name); }

const c: any = [1];
c.constructor = {};
c.constructor[Symbol.species] = 42;
try { c.slice(); out.push("no throw"); } catch (e) { out.push((e as any).constructor.name); }

out.push([1, [2, [3, [4]]]].flat(Infinity).join("-"), (2 in ([0] as any).concat([4, , 6])));
out.push(Array.prototype.concat.call(true)[0] instanceof Boolean);
out.join(",");

// expect: true,true,true,true,true,2,2,4,TypeError,TypeError,1-2-3-4,false,true
