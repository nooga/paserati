// Getters that take a dotted path.
export {};
type Path<T> = T extends object ? {
	[K in keyof T & string]: K | `${K}.${Path<T[K]>}`;
}[keyof T & string] : never;
type At<T, P extends string> = P extends `${infer K}.${infer R}` ? (K extends keyof T ? At<T[K], R> : never) : P extends keyof T ? T[P] : never;
declare const cfg: {
	db: {
		host: string;
		port: number;
	};
	debug: boolean;
};
declare function g1<T, P extends Path<T>>(o: T, p: P): P;
const a: 0 = g1(cfg, "db.port");
declare function g2<T, P extends Path<T>>(o: T, p: P): At<T, P>;
const b: 0 = g2(cfg, "db.port");
declare function g3<P extends Path<typeof cfg>>(p: P): At<typeof cfg, P>;
const c: 0 = g3("db.port");
type Y = Path<typeof cfg>;
const e: 0 = null! as Y;
const f: 0 = g2(cfg, "debug");
g1(cfg, "x");
declare function g4<T, P extends Path<T>>(o: T, p: P): {
	v: At<T, P>;
};
const h: 0 = g4(cfg, "db.port");
declare function g5<T>(o: T): <P extends Path<T>>(p: P) => At<T, P>;
const i: 0 = g5(cfg)("db.host");
class S<T> {
	constructor(private t: T) { }
	get<P extends Path<T>>(p: P): At<T, P> { return null!; }
}
const j: 0 = new S(cfg).get("db.host");
new S(cfg).get("nope");
