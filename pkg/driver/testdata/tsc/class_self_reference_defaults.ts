class O<E extends {} = {}> { e!: E; p = 1; self(): O { return this as any; } each(cb: (o: O) => void) {} list: O[] = []; } declare const o: O<{ a: 1 }>;
const a: null = o.self(); const b: null = o.list; o.each((x) => { const z: null = x; x.nope; x.p.toFixed(); x.e.a; }); const c: string = o.self().p; const d: O = o.self(); const e: { q: 1 } = o.self();
