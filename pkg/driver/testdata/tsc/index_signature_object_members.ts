// Object members come before an index signature, in unions too.
export {};
declare const d: {
	[k: string]: number;
};
d.toString().length;
d.hasOwnProperty("a");
d.foo.toFixed();
d.valueOf();
declare const e: Record<string, {
	a: 1;
}>;
e.toString();
e.constructor.name;
d["toString"];
declare const u: {
	[k: string]: number;
} | string;
u.toString();
declare const m: {
	[k: string]: string;
	toString: string;
};
m.toString.length;
