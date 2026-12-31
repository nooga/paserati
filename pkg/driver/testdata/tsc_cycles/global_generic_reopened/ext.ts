export {};
declare global {
  namespace Hub {
    interface Emitter { on(e: "b", l: (n: number) => void): this; off(b: boolean): this }
    interface Store<T> { get(k: number): T | undefined; clear(): void }
    interface Ctor { new (s: string): string[] }
    interface User { name: string; friends: User[] }
  }
}
