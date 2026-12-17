// expect: ["o2",1]|["mid-1","second"]|2
// paserati#758: a function reached through a tail call gets its own
// `arguments` object, not the one its caller already materialised.
function inner(_a?: any, _b?: any): any {
  return show.apply(undefined, arguments as any);
}
function show(a: any, b: any): any {
  return [a, b];
}
function outer2(): any {
  var n = arguments.length;
  return inner("o2", n);
}
function mid(x: any): any {
  return inner("mid-" + x, "second");
}
function outer(): any {
  var args: any[] = Array(arguments.length),
    i = arguments.length;
  while (i--) args[i] = arguments[i];
  return mid(args[0]);
}
function lenOf(_a?: any, _b?: any): any {
  return arguments.length;
}
function tailToLen(): any {
  var l = arguments.length;
  return lenOf(l, l);
}
JSON.stringify((outer2 as any)(7)) +
  "|" +
  JSON.stringify((outer as any)(1)) +
  "|" +
  (tailToLen as any)(1, 2, 3, 4);
