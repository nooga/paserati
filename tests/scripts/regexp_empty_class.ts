// #739: [^] matches any code unit and [] matches nothing, also when a class
// or class escape follows.
const r = [
  "ab".match(/^[^]*\S$/)![0],
  "ab".match(/^[^]*[b]$/)![0],
  "a b".match(/[^]\S/)![0],
  /^(\s*)([^]*\S)(\s*)$/.exec(" x y ")![2],
  /a[]/.test("a"),
  /a[^]b/.test("a\nb"),
  /x[^]y/.source,
];
JSON.stringify(r);
// expect: ["ab","ab"," b","x y",false,true,"x[^]y"]
