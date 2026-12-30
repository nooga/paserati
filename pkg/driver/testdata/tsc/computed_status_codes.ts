// A type parameter constrained by conditional types over keys and templates of
// numbers: the way fastify types reply.code().
type CC = 1 | 2 | 3;
type Digit = 0 | 1 | 2;
type SN<T extends string> = T extends `${infer N extends number}` ? N : never;
type HttpCodes = SN<`${CC}${Digit}${Digit}`>;
type RK<Key> = [Key] extends [never] ? number :
  Key extends HttpCodes ? Key :
    Key extends `${infer X extends CC}xx` ? SN<`${X}${Digit}${Digit}`> : number;
interface RG0 { Reply?: unknown }
interface RG extends RG0 { Body?: unknown }
interface Schema { response?: unknown }
interface Rep<R extends RG = RG, S extends Schema = Schema> {
  code<C extends keyof S['response'] extends never ? RK<keyof R['Reply']> : keyof S['response'] extends RK<keyof R['Reply']> ? keyof S['response'] : RK<keyof R['Reply']>>(c: C): Rep<R, S>;
}
declare const r1: Rep; r1.code(200);
declare const r2: Rep<{ Body: string }>; r2.code(200);
declare const r3: Rep<{ Reply: string }>; r3.code(200);
declare const r4: Rep<{ Reply: { 200: string } }>; r4.code(200); r4.code(201);
declare const r5: Rep<{ Reply: { '2xx': string } }>; r5.code(200); r5.code(100);
type A1 = keyof RG['Reply']; const a1: A1 = 1;
type A2 = RK<keyof RG['Reply']>; const a2: A2 = "x";
type A3 = keyof Schema['response']; const a3: A3 = 1;
type A4<S extends Schema> = keyof S['response'] extends never ? 1 : 2; const a4: A4<Schema> = 3;
type A5<R extends RG> = RK<keyof R['Reply']>; const a5: A5<RG> = "x";
declare function g<R extends RG = RG, S extends Schema = Schema>(h: (r: Rep<R, S>) => void): void;
g(r => { r.code(200); });
g(r => { r.code("x"); });
