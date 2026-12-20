// expect: true,true,true,true,true,false,true,true,["x","y"]
const r: boolean[] = [
  /^a\r\n$/m.test("a\r\n\r\n"),
  /^a$/m.test("a\rb"),
  /^b/m.test("a\rb"),
  /^b/m.test("a\u2028b"),
  /a$/m.test("a\u2029b"),
  /a$/.test("a\u2029b"), // no m flag: $ is end of input only
  /\^a$/m.test("^a\r"),
  /[^a]$/m.test("b\r"),
];
const lines: string[] = "x\u2028y".match(/^./gm) as string[];
r.join(",") + "," + JSON.stringify(lines);
