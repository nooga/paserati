// A callback's result infers a parameter that has a default.
interface State { value: boolean }
declare const sub: <T = State>(props: { selector?: (state: State) => T; children: (state: T) => void }) => T;
const r1: number = sub({ selector: (state) => { return [state.value] }, children: ([v = false]) => { v; } });
const r2: number = sub({ selector: (state) => [state.value], children: (x) => { const n: number = x; } });
declare const sub2: <T = State>(sel: (state: State) => T) => T;
const r3: number = sub2((state) => { return [state.value] });
