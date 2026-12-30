// expect: 5,a|b,x7

// An accessor pair reads as what its getter returns and takes what its setter
// does, in classes, interfaces and type literals.
class Size {
  private n = 0;
  get value(): number {
    return this.n;
  }
  set value(v: number | string) {
    this.n = Number(v);
  }
}
interface HasTags {
  get tags(): Set<string>;
  set tags(v: Iterable<string>);
  get: number;
  set?: string;
}
type Labelled<T> = { get label(): string; set label(v: T | string) };

const size = new Size();
size.value = "2";
const two: number = size.value;
size.value = 3;
size.value = "3";

let held = new Set<string>();
const tagged: HasTags = {
  get: 1,
  get tags(): Set<string> {
    return held;
  },
  set tags(v: any) {
    held = new Set(v);
  },
};
tagged.tags = ["a", "b"];

let text = "";
const labelled = {
  get label(): string {
    return text;
  },
  set label(v: any) {
    text = "x" + v;
  },
} as Labelled<number>;
labelled.label = 7;

two + size.value + "," + [...tagged.tags].join("|") + "," + labelled.label;
