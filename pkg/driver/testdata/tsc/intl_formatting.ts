// Intl in a module: its services, options and the toLocaleString family.
export {};
const eur = new Intl.NumberFormat("de-DE", { style: "currency", currency: "EUR", minimumFractionDigits: 2 });
eur.format(12).trim();
eur.format(1n);
const day: Intl.DateTimeFormatOptions = { weekday: "long", year: "numeric", month: "short", day: "2-digit" };
new Date().toLocaleDateString("en", day).trim();
new Date().toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", hour12: false });
new Date().toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });
(1234.5).toLocaleString(["en-US"], { maximumFractionDigits: 1 });
(10n).toLocaleString("en");
["b", "a"].sort(new Intl.Collator("en", { numeric: true, sensitivity: "base" }).compare);
"a".localeCompare("b", undefined, { sensitivity: "base" });
"a".toLocaleUpperCase(["tr"]);
const tz: string = Intl.DateTimeFormat().resolvedOptions().timeZone;
const rule = new Intl.PluralRules("en").select(1);
const labels: Record<Intl.LDMLPluralRule, string> = { zero: "", one: "x", two: "", few: "", many: "", other: "" };
labels[rule].trim();
new Intl.ListFormat("en", { style: "long", type: "conjunction" }).format(["a", "b"]).trim();
for (const p of new Intl.DateTimeFormat("en").formatToParts(new Date()))
	p.type.trim() + p.value;
function fmt(n: number, opts?: Intl.NumberFormatOptions): string { return new Intl.NumberFormat(undefined, { notation: "compact", ...opts }).format(n); }
fmt(1, { compactDisplay: "short" });
new Intl.NumberFormat("en", { style: "money" });
new Date().toLocaleDateString("en", { year: "long" });
const bad: Intl.DateTimeFormatOptions = { yeer: "numeric" };
"a".localeCompare(1);
(1).toLocaleString("en", { digits: 1 });
eur.fmt(1);
const n: number = eur.format(1);
const o = { style: "currency" };
new Intl.NumberFormat("en", o);
