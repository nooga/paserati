declare function wrap<A extends unknown[]>(f: (...a: A) => void): (...a: A) => void; declare function w2<F extends (...a: any[]) => any>(f: F): F; declare function debounce<A extends unknown[], R>(f: (...a: A) => R, ms?: number): (...a: A) => R; interface Opt { cancelable?: boolean; n?: number }
const a1: (o?: Opt) => void = wrap(({ cancelable } = {}) => { const s: boolean | undefined = cancelable; });
const a2: (o?: Opt) => void = wrap(({ cancelable = false, n = 1 } = {}) => { cancelable.valueOf(); n.toFixed(); });
const a3: () => void = wrap(({ cancelable } = {}) => { cancelable; });
const a4: () => void = debounce(({ cancelable } = {}) => { cancelable; }, 5);
const a5: (o?: Opt) => number = debounce(({ n = 2 } = {}) => n * 2);
const a6: (o?: Opt) => void = w2(({ cancelable } = {}) => { cancelable; });
const a7 = debounce((x = 5, { n } = { n: 2 }) => { x.toFixed(); n.toFixed(); return n; }); a7(1, { n: 2 }).toFixed(); a7();
interface H { on: (o?: Opt) => void; off: () => void } const h: H = { on: wrap(({ n } = {}) => { n; }), off: wrap(({ n } = {}) => { n; }) };
function mk(): (o?: Opt) => void { return wrap(({ n } = {}) => { n; }); }
