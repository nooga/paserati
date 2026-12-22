// Inside its function an optional parameter may be undefined; narrowing
// removes that, and survives into a closure once nothing assigns it any more.
// expect: 1|4|dflt|3|2.0
function len(s?: string): number { return s ? s.length : 1; }
function defaulted(s?: string) {
  if (s === undefined) s = "dflt";
  return () => s.toUpperCase().toLowerCase();
}
function viaChain(o?: { items?: number[] }) {
  return o?.items?.length ?? 3;
}
enum Level { Low = 1, High = 2 }
function show(l?: Level) { return l === undefined ? "none" : l.toFixed(1); }
[len(), len("four"), defaulted()(), viaChain(), show(Level.High)].join("|");
