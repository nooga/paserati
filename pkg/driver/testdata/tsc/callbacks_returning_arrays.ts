// Callbacks returning arrays, objects and promises of an inferred type.
declare function a1<T>(f: (c?: string) => {
	items: T[];
}): T[];
a1(c => ({ items: [{ id: 1 }] }))[0].id.toFixed();
a1(() => ({ items: [{ id: 1 }] }))[0].id.toFixed();
a1(function () { return { items: [{ id: 1 }] }; })[0].id.toFixed();
a1(() => { return { items: [{ id: 1 }] }; })[0].id.toFixed();
declare function a2<T>(f: () => T[]): T;
a2(() => [{ id: 1 }]).id.toFixed();
declare function a3<T>(f: (c: string) => T[]): T;
a3(c => [{ id: 1 }]).id.toFixed();
a3(c => [1]).toFixed();
declare function a4<T>(f: (c: string) => {
	item: T;
}): T;
a4(c => ({ item: { id: 1 } })).id.toFixed();
declare function a5<T>(f: () => Promise<T[]>): T;
a5(async () => [{ id: 1 }]).id.toFixed();
declare function a6<T>(f: () => Promise<{
	items: T[];
}>): T;
a6(async () => ({ items: [{ id: 1 }] })).id.toFixed();
a6(async () => ({ items: ["x"] })).trim();
a6(async () => { return { items: [{ id: 1 }] }; }).id.toFixed();
