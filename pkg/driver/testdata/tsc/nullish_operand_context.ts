const cv = new Map<string, Set<string>>();
const c1 = cv.get("a") ?? new Set(); const s1: null = c1; const t1: string[] = [...c1].sort(); const t2: string[] = [...c1].sort().slice(0, 3);
const o: { s: string[] } = { s: [...c1].sort().slice(0, 3) }; declare function f(x: { s: string[] }): void; f({ s: [...c1].sort().slice(0, 3) }); f({ s: [...c1] }); f({ s: [...c1].sort() });
function g() { for (const k of ["a"]) { const c2 = cv.get(k) ?? new Set(); const s2: null = c2; const c3 = cv.get(k) || new Set(); const s3: null = c3; } }
const m = new Map<string, number[]>(); const l1 = m.get("a") ?? []; const s4: null = l1; const l2 = m.get("a") ?? new Array(); const s5: null = l2; const mm = new Map<string, Map<string, number>>(); const l3 = mm.get("a") ?? new Map(); const s6: null = l3;
