// Functions are compiled before the enums and namespaces they mention.
export function all() { return [Local.B, Shared.On, Space.get(), Space.Inner.Z, Later.Q, Typed.size({ n: 2 })].join(); }
enum Local { A, B }
export enum Shared { Off, On }
export const enum Fixed { Nine = 9 }
enum Listed { One = 1 }
enum Later { Q = "q" }
export namespace Space { export enum Inner { Z = "z" } export const get = () => Inner.Z + Local.B; }
export namespace Typed { export interface Box { n: number } export function size(b: Box) { return b.n; } }
export { Listed, Listed as Renamed };
