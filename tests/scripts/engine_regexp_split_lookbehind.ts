// skip-typecheck
// expect: ["a\n","b"]|["a",null,"b"]
JSON.stringify("a\nb".split(/(?<=\n)/)) + "|" + JSON.stringify("ab".split(/(?<=a)(x)?/));
