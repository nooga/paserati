// expect: 6
const bytes = new Uint8Array([1, 2, 3]);
class Sum extends Uint8Array {
  total() { return this.reduce((a, b) => a + b, 0); }
}
const t: number = new Sum(bytes).total();
const hex: string = Array.from(Uint8Array.from("ab", c => c.charCodeAt(0)), b => b.toString(16)).join("");
hex === "6162" ? t : 0;
