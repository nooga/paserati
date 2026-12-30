// expect: 3
// A conditional type's tuple pattern may have elements after its rest.
type Last<T extends any[]> = T extends [...any[], infer L] ? L : never;
type Init<T extends any[]> = T extends [...infer I, any] ? I : never;
type Ends<T extends any[]> = T extends [...any[], string] ? "yes" : "no";
type Pair<T extends any[]> = T extends [...infer P extends [any, any], any] ? P : never;
type Swap<F> = F extends (...args: [...infer I, infer L]) => void ? (last: L, ...rest: I) => void : never;

const last: Last<[1, 2, 3]> = 3;
const init: Init<[1, 2, 3]> = [1, 2];
const none: Last<[]>[] = [];
const yes: Ends<[1, "a"]> = "yes";
const no: Ends<["a", 1]> = "no";
const openEnded: Ends<string[]> = "no";
const pair: Pair<[1, 2, 3]> = [1, 2];
const swapped: Swap<(a: string, b: number) => void> = (n, s) => { n.toFixed(); s.length; };
last;
