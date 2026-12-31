// thisArg of the callback methods, and match ?? [].
[1].map(function (x) { return x; }, {});
[1].filter(x => x, 1);
[1].forEach(x => x, 1);
[1].some(x => x, 1);
[1].every(x => x, 1);
[1].find(x => x, 1);
[1].findIndex(x => x, 1);
[1].findLast(x => x, 1);
[1].flatMap(x => [x], 1);
[1].findLastIndex(x => x, 1);
Array.from([1], x => x, 1);
new Map([[1, 2]]).forEach((v, k) => v + k, 1);
new Set([1]).forEach(v => v, 1);
const e = "a".match(/b/) || [];
const n: null = e;
e.length;
for (const x of e)
	x.trim();
e.map(x => x.trim());
