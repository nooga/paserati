// A top-level function declaration's own name inside its body is the outer
// binding, not a private copy: assigning to it replaces the global.
function selfAssign(): number {
  (selfAssign as any) = 42;
  return 1;
}
const first = selfAssign();
`${first}|${typeof selfAssign}|${selfAssign}`;

// expect: 1|number|42
