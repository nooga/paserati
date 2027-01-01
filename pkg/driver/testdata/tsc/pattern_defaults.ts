// Defaults in patterns, of declarations, loops, parameters and assignments.
interface P {
	name: string;
	price: number;
	tags?: string[];
	dims?: {
		w: number;
	} | null;
	o?: {
		p?: number;
	};
}
declare const ps: P[];
declare const p: P;
for (const { tags = [] } of ps)
	for (const t of tags) {
		const k: 0 = t;
	}
const { tags = [] } = p;
const k1: 0 = tags;
function f({ tags = [] }: P) { const k: 0 = tags; }
ps.map(({ tags = [], o: { p = 1 } = {} }) => { const k: 0 = tags; const m: 0 = p; });
for (const { o = {}, o: { p: z = "s" } = {} } of ps) {
	const k: 0 = o;
	const m: 0 = z;
}
let tg;
({ tags: tg = [] } = p);
const [x = []] = [] as string[][];
const k3: 0 = x;
for (const [a = []] of [] as string[][][]) {
	const k: 0 = a;
}
