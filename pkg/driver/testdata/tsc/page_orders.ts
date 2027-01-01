// CSV, pagination, grouping, money
export {};
type Row = Record<string, string>;
interface Column<T> { key: keyof T & string; title: string; format?: (v: T[keyof T], row: T) => string; align?: "left" | "right" }
interface Order { id: number; customer: string; total: number; items: { sku: string; qty: number; price: number }[]; placedAt: Date; status: "new" | "paid" | "shipped" | "cancelled"; note?: string }

function parseCsv(text: string, sep = ","): Row[] {
  const [head, ...lines] = text.trim().split(/\r?\n/);
  const keys = head.split(sep).map((h) => h.trim());
  return lines.filter(Boolean).map((line) => {
    const cells = line.split(sep);
    return Object.fromEntries(keys.map((k, i) => [k, cells[i] ?? ""]));
  });
}

function table<T extends object>(rows: readonly T[], columns: Column<T>[]): string {
  const widths = columns.map((c) => Math.max(c.title.length, ...rows.map((r) => String(r[c.key]).length)));
  const line = (cells: string[]) => cells.map((c, i) => (columns[i].align === "right" ? c.padStart(widths[i]) : c.padEnd(widths[i]))).join(" | ");
  const out = [line(columns.map((c) => c.title))];
  for (const row of rows) {
    out.push(line(columns.map(({ key, format }) => (format ? format(row[key], row) : String(row[key])))));
  }
  return out.join("\n");
}

const orders: Order[] = [
  { id: 1, customer: "ann", total: 30, items: [{ sku: "a", qty: 1, price: 30 }], placedAt: new Date(2024, 1, 2), status: "new" },
  { id: 2, customer: "bob", total: 12.5, items: [], placedAt: new Date(), status: "paid", note: "gift" },
];

table(orders, [{ key: "id", title: "#", align: "right" }, { key: "total", title: "Total", format: (v) => `$${v}` }]);
table(orders, [{ key: "nope", title: "#" }]);

function groupBy<T, K extends PropertyKey>(xs: Iterable<T>, f: (x: T) => K): Map<K, T[]> {
  const out = new Map<K, T[]>();
  for (const x of xs) {
    const k = f(x);
    const list = out.get(k);
    if (list) list.push(x);
    else out.set(k, [x]);
  }
  return out;
}
const byStatus = groupBy(orders, (o) => o.status);
byStatus.get("paid")?.map((o) => o.total.toFixed(2));
byStatus.get("lost");
const totals = [...byStatus].map(([status, list]) => ({ status, sum: list.reduce((n, o) => n + o.total, 0) }));
totals.sort((a, b) => b.sum - a.sum || a.status.localeCompare(b.status));
const top: string = totals[0].sum;

interface Page<T> { items: T[]; page: number; pages: number; next?: number; prev?: number }
function paginate<T>(xs: T[], { page = 1, size = 10 }: { page?: number; size?: number } = {}): Page<T> {
  const pages = Math.ceil(xs.length / size) || 1;
  const p = Math.min(Math.max(1, page), pages);
  return { items: xs.slice((p - 1) * size, p * size), page: p, pages, ...(p < pages && { next: p + 1 }), ...(p > 1 && { prev: p - 1 }) };
}
const pg = paginate(orders, { size: 1 });
pg.next.toFixed();
pg.items[0].customer.toUpperCase();

class Money {
  static readonly ZERO = new Money(0n, "USD");
  private constructor(readonly cents: bigint, readonly currency: "USD" | "EUR") {}
  static parse(s: string, currency: Money["currency"] = "USD"): Money {
    const m = /^(-?)(\d+)(?:\.(\d{1,2}))?$/.exec(s);
    if (!m) throw new RangeError(`bad amount: ${s}`);
    const [, sign, whole, frac = ""] = m;
    const abs = BigInt(whole) * 100n + BigInt(frac.padEnd(2, "0"));
    return new Money(sign ? -abs : abs, currency);
  }
  plus(o: Money) {
    if (o.currency !== this.currency) throw new TypeError("currency");
    return new Money(this.cents + o.cents, this.currency);
  }
  get negative() { return this.cents < 0n; }
  toString() { const a = this.negative ? -this.cents : this.cents; return `${this.negative ? "-" : ""}${a / 100n}.${String(a % 100n).padStart(2, "0")}`; }
  static sum(...ms: Money[]) { return ms.reduce((a, b) => a.plus(b), Money.ZERO); }
}
Money.sum(Money.parse("1.50"), Money.parse("2", "EUR")).cents.toString();
new Money(1n, "USD");
Money.parse("1").currency = "EUR";

const label = (s: Order["status"]) => {
  switch (s) {
    case "new": return "New";
    case "paid": return "Paid";
    case "shipped": return "On its way";
    case "cancelled": return "Cancelled";
  }
};
const labels = orders.map((o) => label(o.status).toUpperCase());
const diff = <T extends object>(a: T, b: T) => (Object.keys(a) as (keyof T)[]).filter((k) => a[k] !== b[k]).reduce<Partial<T>>((d, k) => ({ ...d, [k]: b[k] }), {});
diff(orders[0], orders[1]).customer?.length;
diff(orders[0], orders[1]).customer.length;
const sorted = orders.toSorted((a, b) => +a.placedAt - +b.placedAt).at(-1);
sorted?.items.flatMap((i) => Array.from({ length: i.qty }, () => i.sku)).join();
sorted.items;
const maxBy = <T,>(xs: T[], f: (x: T) => number) => xs.reduce<T | undefined>((m, x) => (m === undefined || f(x) > f(m) ? x : m), undefined);
maxBy(orders, (o) => o.total)?.customer.trim();
maxBy(orders, (o) => o.customer);
