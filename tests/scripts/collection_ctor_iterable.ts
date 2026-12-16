// Map/Set/WeakMap/WeakSet constructors consume any iterable through the
// instance's own set/add (AddEntriesFromIterable), closing the iterator when
// an entry is not an object, and require `new`.
const out: string[] = [];
function* pairs() { yield [1, "a"]; yield [2, "b"]; }
out.push(String(new Map(pairs() as any).get(2)));
out.push(String(new Set(new Set([1, 2, 3])).size));
out.push(String(new Set("abca").size));

let closed = false;
const it: any = {
  [Symbol.iterator]() {
    return { next() { return { value: 1, done: false }; }, return() { closed = true; return {}; } };
  },
};
try { new Map(it); } catch (e) { out.push((e as any).constructor.name + ":" + closed); }

const seen: any[] = [];
class LoggingSet extends Set<number> {
  add(v: number) { seen.push(v); return super.add(v); }
}
new LoggingSet([4, 5]);
out.push(seen.join(","));
try { (Map as any)(); } catch (e) { out.push((e as any).constructor.name); }

out.push(String(new Date(2016, 6, 1, 12.9).getHours()));
out.push(String((Date as any).UTC(2017)));
out.push(new Date(Date.UTC(-1, 0)).toISOString());
out.join("|");
// expect: b|3|3|TypeError:true|4,5|TypeError|12|1483228800000|-000001-01-01T00:00:00.000Z
