class B<T> { v!: T; each(cb: (o: B<string>) => void) {} me(): B<string> { return null!; } } declare const b: B<number>;
b.each((x) => { const z: null = x; const y: number = x; const w: { q: 1 } = x; let n: null; n = x; take(x); }); const z2: null = b.me(); declare function take(x: null): void;
