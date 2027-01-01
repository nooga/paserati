const enum BarEnum { bar1 = 1, bar2 = 2 }
type UnionOfBar = { type: BarEnum.bar1 } | { type: BarEnum.bar2 };
function func3(value: Partial<UnionOfBar>, v2: UnionOfBar) {
    const q: { z: 1 } = value;
    if (value.type !== undefined) {
        const a: { z: 1 } = value; const b: { z: 1 } = value.type;
        switch (value.type) {
            case BarEnum.bar1: break;
            case BarEnum.bar2: break;
            default: const c: { z: 1 } = value; const d: { z: 1 } = value.type;
        }
    }
    switch (v2.type) { case BarEnum.bar1: break; case BarEnum.bar2: break; default: const c: { z: 1 } = v2; const d: { z: 1 } = v2.type; const e: never = v2.type; }
}
type PropDesc<T> = { value?: T; get?(): T; set?(value: T): void; }
type PropDescMap<T> = { [K in keyof T]: PropDesc<T[K]>; }
declare function defineProps<T, U>(obj: T, descs: PropDescMap<U> & ThisType<T>): T & U;
declare function defineProps2<T, U>(obj: T, descs: PropDescMap<U>): T & U;
declare const p1: { x: number };
const p12: never = defineProps(p1, { foo: { value: 42 }, bar: { get(): number { return this.x; }, set(value: number) { this.x = value; } } });
const p13: never = defineProps2(p1, { foo: { value: 42 }, bar: { get(): number { return 1; }, set(value: number) { } } });
interface Comp { el: string; init(): void; data: any }
declare function reg<T extends object>(name: string, c: T & Partial<Comp> & ThisType<T & Comp>): T;
declare function reg2<T extends object>(name: string, c: T & Partial<Comp>): T;
const r1 = reg("a", { schema: { a: { parse() { return [true]; } } }, init() { this.el; }, multiply(f: number) { return f * this.data.x; } });
const r2 = reg2("a", { schema: { a: { parse() { return [true]; } } }, init() { }, multiply(f: number) { return f; } });
function fn2(n: number) { return fn2(n); }
const nev: never = fn2(1);
type DeepPromised<T> = { [TKey in keyof T]: T[TKey] | DeepPromised<T[TKey]> | Promise<DeepPromised<T[TKey]>> };
declare function fun<T>(d: DeepPromised<T>): T;
declare const dp: DeepPromised<{ [name: string]: {} | null | undefined }>;
