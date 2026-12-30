// expect: 1

// Every '(' may start an arrow function. A '(' already found not to is not
// tried again, or each nesting level would double the parse.
const x = ((((((((((((((((((((((((((((((((1))))))))))))))))))))))))))))))));

// A parenthesized assignment inside another reads the same way.
let E: number;
(E = (E = (E = (E = (E = (E = (E = (E = (E = (E = (E = (E = (E = (E = (E = (E = (E = (E = (E = (E = 1))))))))))))))))))));

x;
E;
