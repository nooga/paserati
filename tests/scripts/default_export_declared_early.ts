// expect: 3
// `export default class` declares its name, as a type, for the whole module.
export function size(s: Shape): number { return s.size; }
export let last: Shape | undefined;
export default class Shape { size = 3; }
size({ size: 3 });
