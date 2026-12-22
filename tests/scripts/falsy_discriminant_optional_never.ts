// expect: ok|failed: bad|ok
// `if (r.err)` tells the members of a result union apart although neither
// property is a literal: err is only ever undefined in the first member.
type Result = { value: string; err?: never } | { value?: never; err: { message: string } };
function read(r: Result): string {
  if (r.err) return "failed: " + r.err.message;
  return r.value;
}
function read2(r: Result): string {
  return r.err ? r.err.message : r.value;
}
[read({ value: "ok" }), read({ err: { message: "bad" } }), read2({ value: "ok" })].join("|");
