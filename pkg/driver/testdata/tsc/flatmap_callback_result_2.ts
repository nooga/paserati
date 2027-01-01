type P = [number, number];
const a: P[] = [1].flatMap((z) => [[z, z]]);
const b: P | readonly P[] = [[1, 2]]; const b2: P | P[] = [[1, 2], [3, 4]];
const c: P[] = [1].flatMap((z) => { return [[z, z]]; });
const d: P[] = [1].flatMap((z) => (z ? [[z, z]] : []));
const e: P[] = [1].map((z) => [z, z]);
const f: P[] = [1].flatMap((z) => [z, z]);
