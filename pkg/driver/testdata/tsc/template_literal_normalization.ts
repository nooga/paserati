// Template literal types with never, unions and nested templates in them.
type N1 = `a${never}`; const n1: N1 = "a";
type N2 = `${"a"|"b"}-${string}`; const n2: N2 = "c-";  const n3: 1 = null! as N2;
type N4 = `${string}`; const n4: N4 = 1 as any as string; const n5: 1 = null! as `${string}${string}`;
type N6 = `x${`y${number}`}z`; const n6: 1 = null! as N6;
declare function g<S extends string>(e: S): S; declare const s: string, n: number;
const r1: 1 = g(`a${s}`); const r2: 1 = g(`a${n}`); const r3: 1 = g(`a${1}`);
declare function gg<S extends string>(e: { x: S }): S; const r4: 1 = gg({ x: `a${n}` });
declare function h<S>(e: S): S; const r5: 1 = h(`a${n}`);
const u: `/${string}` = `/${s}`; const v: `/${number}` = `/${s}`;
declare function route<P extends `/${string}`>(p: P): P; route(`/${s}/x`); route(`${s}/x`); const r6: 1 = route(`/${n}/x`);
