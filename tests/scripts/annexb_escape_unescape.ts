// The Annex B globals escape/unescape exist (real npm code calls them).
const r = [
  escape("a b+ü€@*_-./"),
  unescape("%u20AC%41%zz%u12"),
  unescape(escape("ü€x")),
  escape.length,
];
JSON.stringify(r);
// expect: ["a%20b+%FC%u20AC@*_-./","€A%zz%u12","ü€x",1]
