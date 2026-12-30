export interface Req<A = unknown, B = 1> { a: A; b: B; me(): Req<A, B> }
export interface Inst<L = 1> { l: L; hook(f: (r: Req) => void): this; req: Req<string> }
export interface Plain { p: number }
export interface UsesPlain extends Plain { u: Req }
export type Fn = (r: Req<number>, p: Plain) => void;
export declare function make(): Inst;
export class K { k = 1 }
export type Al = { al: 1 };
