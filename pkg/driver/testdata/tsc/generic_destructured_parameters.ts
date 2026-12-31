// Generic functions with destructured parameters.
namespace N1 {
  function q<T extends { id: string }>({ id }: T) { return id; }
  const q1 = function <T extends { id: string }>({ id }: T): T["id"] { return id; };
  const q2 = { m<T extends { id: string }>({ id }: T) { return id; } };
  function q3<T extends { id: string }>([a, b]: T[]): T { return a ?? b; }
  function q4<T extends { id: string }>(k: T, { id }: T = k): T | string { return id ? k : id; }
  class Q { m<T extends { id: string }>({ id }: T, u: T): T { return id ? u : u; } static s<K extends string, V>([k, v]: [K, V]): Record<K, V> { return { [k]: v } as Record<K, V>; } }
  q({ id: "a" }).trim(); q2.m({ id: "a", n: 1 }).trim(); q3([{ id: "a", n: 1 }]).n.toFixed();
  Q.s(["a", 1]).a.toFixed();
  function fetchAll<T, R>({ items, load, limit = 3 }: { items: T[]; load: (t: T) => Promise<R>; limit?: number }): Promise<R[]> { return Promise.all(items.slice(0, limit).map(load)) as Promise<R[]>; }
  fetchAll({ items: [1], load: async n => n.toFixed() }).then(r => r[0].trim());
}
namespace N2 {
  class Q { static s<K extends string, V>(kv: [K, V]): V { return kv[1]; } m<K extends string, V>(kv: [K, V]): V { return kv[1]; } }
  Q.s(["a", 1]).toFixed();
  new Q().m(["a", 1]).toFixed();
  function f<K extends string, V>(kv: [K, V]): V { return kv[1]; }
  f(["a", 1]).toFixed();
  function g<K, V>(kv: [K, V]): V { return kv[1]; }
  g(["a", 1]).toFixed();
  function h<K extends string, V>(kv: [K, V]): Record<K, V> { return { [kv[0]]: kv[1] } as Record<K, V>; }
  h(["a", 1]).a.toFixed();
  declare function h2<K extends string, V>(kv: [K, V]): Record<K, V>; h2(["a", 1]).a.toFixed();
}
