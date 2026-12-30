// A primitive has no string index signature.
const x: Record<string, string | number> = 5; // error
const y: { [P in string]: string } = "s"; // error
const z: { [k: string]: number } = 5; // error
declare function f<T extends Record<string, string>>(v: T): T;
f(5); // error
const w: Readonly<Record<string, string>> = 5; // error
