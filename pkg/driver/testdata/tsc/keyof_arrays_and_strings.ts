// The keys of arrays, tuples and strings.
type K = keyof readonly [{ a: 1 }, { b: 2 }]; const k: K = "zz"; const k2: K = "0"; const k3: K = "length"; const k4: K = 5; const k5: K = "2"; const k6: K = "map";
type E = Extract<keyof readonly [1, 2], `${number}`>; const e: E = 5; const e2: E = "1"; const e3: E = "2";
type A = keyof string[]; const a: A = "zz"; const a1: A = "0"; const a2: A = 0; const a3: A = "push"; const a4: A = "length";
type S = keyof string; const s: S = "zz"; const s1: S = 0; const s2: S = "slice";
type EA = Extract<keyof string[], `${number}`>; const ea: EA = "1";
type EN = Extract<keyof string[], string>; const en: EN = "x"; const en1: EN = "map";
