// Callbacks returning arrays of an inferred type.
declare function pg<T>(f: (c?: string) => Promise<{
	items: T[];
	next?: string;
}>): T[];
declare function pg0<T>(f: (c?: string) => Promise<{
	items: T[];
	next: string | undefined;
}>): T[];
declare function pg1<T>(f: (c?: string) => {
	items: T[];
	next?: string;
}): T[];
pg(async (c) => ({ items: [{ id: 1 }], next: "n" }))[0].id.toFixed();
pg(async (c) => ({ items: [{ id: 1 }], next: c ? undefined : "n" }))[0].id.toFixed();
pg1(c => ({ items: [{ id: 1 }], next: c ? undefined : "n" }))[0].id.toFixed();
pg0(async (c) => ({ items: [{ id: 1 }], next: c ? undefined : "n" }))[0].id.toFixed();
pg(async () => { const items = [{ id: 1 }]; return { items }; })[0].id.toFixed();
