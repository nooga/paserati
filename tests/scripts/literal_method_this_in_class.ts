// expect: 1:7:4
// A method of a contextually typed literal does not get the enclosing class's
// `this`.
interface Counter { count: number; next(): number }
type Options<D, M> = { data: D; methods: M & ThisType<D & M> };
function build<D, M>(o: Options<D, M>): D & M { return Object.assign({}, o.data, o.methods) as D & M; }
class Host {
  name = "host";
  counter(): Counter {
    return { count: 0, next() { return ++this.count; } };
  }
  point() {
    return build({ data: { x: 3 }, methods: { move(by: number) { this.x += by; return this.x; } } });
  }
}
const h = new Host();
const pt = h.point();
`${h.counter().next()}:${pt.move(4)}:${build({ data: { y: 4 }, methods: { get2() { return this.y; } } }).get2()}`;
