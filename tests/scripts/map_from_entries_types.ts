// expect: 3
const stock: Record<string, number> = { apples: 1, pears: 2 };
const byName = new Map(Object.entries(stock));
const total: number = [...byName.values()].reduce((a, b) => a + b, 0);
const names: string[] = [...byName.keys()].map(name => name.toUpperCase());
names.length === 2 ? total : 0;
