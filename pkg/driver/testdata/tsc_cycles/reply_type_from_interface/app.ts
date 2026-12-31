import { Schema, Reply, Handler } from "./types";

// Schema has no members yet when types.ts first uses it, wherever checking starts.
export interface App {
  notFound<S extends Schema = Schema>(handler: Handler<S>): App;
  notFound<S extends Schema = Schema>(options: { early: true }, handler: Handler<S>): App;
}
export interface Registered { app: App; reply: Reply }

declare const app: App;
app.notFound((n, reply) => { reply.send(1); reply.send(); reply.nope; });
app.notFound(n => n.nope);
app.notFound(n => 5);
app.notFound(async (n, reply) => { reply.send("x"); return 1; });
app.notFound({ early: true }, (n, reply) => { reply.send(); reply.status("x"); });
app.notFound({ early: 1 }, n => 5);
app.notFound<{ response: { ok: string } }>((n, reply) => { reply.send("x"); reply.send(1); });
app.notFound<{ response: { ok: string } }>((n, reply) => { reply.send(); });
