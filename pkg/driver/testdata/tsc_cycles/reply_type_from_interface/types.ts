import { App } from "./app";
import { Schema } from "./schema";
export { Schema } from "./schema";

type UndefinedToUnknown<T> = [T] extends [undefined] ? unknown : T;
type ByStatus<S extends Schema> = { [K in keyof S["response"]]: S["response"][K] } extends infer R ? R[keyof R] : unknown;
export type ReplyType<S extends Schema> = UndefinedToUnknown<ByStatus<S>>;
export type SendArgs<R> = unknown extends R ? [payload?: R] : [R] extends [undefined | void] ? [payload?: R] : [payload: R];
export interface Reply<S extends Schema = Schema, R = ReplyType<S>> {
  send(...args: SendArgs<R>): Reply<S, R>;
  status(code: number): Reply<S, R>;
  app: App;
}
type Returns<S extends Schema> = ReplyType<S> extends infer R ? R | void | Promise<R | void> : unknown;
export type Handler<S extends Schema> = (n: number, reply: Reply<S>) => Returns<S>;
