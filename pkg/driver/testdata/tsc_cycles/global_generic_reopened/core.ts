declare global {
  namespace Hub {
    interface Emitter { on(e: "a", l: () => void): this; off(n: number): this }
    interface Store<T> { get(k: string): T; set(k: string, v: T): this; <U>(u: U): [T, U] }
    interface Ctor { new (n: number): Date }
    interface User {}
    type Id = string;
  }
}
export interface Emitter extends Hub.Emitter { mine: number }
export interface Store<T> extends Hub.Store<T[]> { size: number }
export interface Two<A, B> extends Store<A> { b: B }
export interface Ctor extends Hub.Ctor { tag: string }
export interface User extends Hub.User { id: Hub.Id }
export interface Hub { user: User; two: Two<string, number> }
export declare const hub: Hub, em: Emitter, ctor: Ctor;
