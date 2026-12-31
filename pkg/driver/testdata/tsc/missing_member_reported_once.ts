// A call of a missing member reports the member only, however often its arrow is checked.
Promise.resolve(1).then(x => x.trim());
[1].map(x => x.trim()); declare function g<T>(f: (x: number) => T): T; g(x => x.trim()); g((x) => { return x.trim(); }); declare function h(f: (x: number) => string): void; h(x => x.trim());
declare const o: { then<T>(cb: (x: number) => T): T }; o.then(x => x.trim());
declare function m<U>(f: (x: number) => U): U[]; m(x => x.trim());
declare function k<U>(f: (x: number, i: number) => U): U; k(x => x.trim());
declare const o3: { m<U>(f: (x: number) => U): U }; o3.m(x => x.trim());
declare const o2: { m<U, V>(f: (x: number) => U, g?: (x: number) => V): U }; o2.m(x => x.trim());
function ff() { [1].map(x => x.trim()); }
