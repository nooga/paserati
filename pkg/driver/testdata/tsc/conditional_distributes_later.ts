interface B { own: 1; x: number; m: string }
type E<T, K> = Exclude<keyof T, K>;
const e: E<B, 'own'> = 'own';
const e2: E<B, 'own'> = 'x';
type W<T> = T extends string ? { s: T } : { o: T };
type I<T extends { k: any }> = W<T['k']>;
declare const w: I<{ k: 'a' | 1 }>;
const q: { s: 'a' } | { o: 1 } = w;
const q2: { s: 'a' } = w;
type KW<T> = W<keyof T>;
declare const kw: KW<B>;
const q3: { s: 'own' } | { s: 'x' } | { s: 'm' } = kw;
type NN<T extends { k?: any }> = NonNullable<T['k']>;
const nn: NN<{ k?: 1 | 2 }> = undefined;
function f<T extends { k: 'a' | 1 }>(t: T): I<T> { return null as any; }
const fr: { s: 'a' } | { o: 1 } = f({ k: 'a' as 'a' | 1 });
