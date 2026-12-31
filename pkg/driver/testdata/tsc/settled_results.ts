// Promise.allSettled results are a union told apart by status.
declare const nums: Promise<number>[];
declare function named(): Promise<{ s: string }>;

async function loops() {
  const rs = await Promise.allSettled(nums);
  for (const r of rs) {
    if (r.status === "fulfilled") r.value.toFixed();
    else String(r.reason);
    r.value;
    r.reason;
  }
  const values: number[] = rs.filter(r => r.status === "fulfilled").map(r => r.value);
  const reasons: any[] = rs.filter(r => r.status === "rejected").map(r => r.reason);
  const wrong: string[] = rs.filter(r => r.status === "fulfilled").map(r => r.value);
  const first: number | undefined = rs.find(r => r.status === "fulfilled")?.value;
  if (rs.every(r => r.status === "fulfilled")) rs.map(r => r.value.toFixed());
  rs.map(r => r.value);
  rs.flatMap(r => r.status === "fulfilled" ? [r.value] : []).map(n => n.toFixed());
  return rs.reduce((sum, r) => sum + (r.status === "fulfilled" ? r.value : 0), 0);
}

async function tuples() {
  const [x, y] = await Promise.allSettled([Promise.resolve(1), named()]);
  if (x.status === "fulfilled") x.value.toFixed();
  if (y.status === "fulfilled") y.value.s.trim();
  if (y.status === "fulfilled") y.value.toFixed();
  x.value;
  if ("value" in x) x.value.toFixed();
  if (x.status === "pending") x;
  if (y.status === "rejected") throw y.reason;
  y.value.s;
  y.reason;
}

async function tupleSearches() {
  const rs = await Promise.allSettled([Promise.resolve(1), Promise.resolve("a")]);
  const first: number | string | undefined = rs.find(r => r.status === "fulfilled")?.value;
  const all: (number | string)[] = rs.filter(r => r.status === "fulfilled").map(r => r.value);
  if (rs.every(r => r.status === "fulfilled")) for (const r of rs) r.value;
  if (rs.some(r => r.status === "fulfilled")) for (const r of rs) r.value;
  const wrong: number | undefined = rs.find(r => r.status === "fulfilled")?.value;
}

Promise.allSettled(nums).then(rs => {
  rs.forEach(r => r.status === "fulfilled" ? r.value.toFixed() : r.reason);
  const s: string = rs;
});

async function generic<T>(ps: Promise<T>[]) {
  const out: T[] = [];
  for (const r of await Promise.allSettled(ps)) {
    switch (r.status) {
      case "fulfilled": out.push(r.value); break;
      case "rejected": out.push(r.value); break;
    }
  }
  const guarded = (await Promise.allSettled(nums)).filter((r): r is PromiseFulfilledResult<number> => r.status === "fulfilled").map(r => r.value);
  return { out, guarded };
}
export {};
