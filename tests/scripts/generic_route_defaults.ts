// A web framework's typed routes: type parameters left to their defaults, a
// handler whose type is computed from them, and typed replies.
// expect: 200:u1|201:7|late

interface Route { Params?: unknown; Reply?: unknown }
type Payload<R extends Route> = keyof R["Reply"] extends never ? unknown : R["Reply"][keyof R["Reply"]];
type SendArgs<T> = unknown extends T ? [payload?: T] : [payload: T];

interface Reply<R extends Route = Route> {
  code(status: number): Reply<R>;
  send(...args: SendArgs<Payload<R>>): Reply<R>;
  text(): string;
}
type Handler<R extends Route> = (params: R["Params"], reply: Reply<R>) => Reply<R> | Promise<Reply<R>>;

class Out<R extends Route> implements Reply<R> {
  status = 200;
  body = "";
  code(status: number) { this.status = status; return this; }
  send(...args: SendArgs<Payload<R>>) { this.body = String(args[0]); return this; }
  text() { return this.status + ":" + this.body; }
}

function route<R extends Route = Route>(path: string, handler: Handler<R>): (params: R["Params"]) => string;
function route<R extends Route = Route>(path: string, opts: { note?: string }, handler: Handler<R>): (params: R["Params"]) => string;
function route(path: string, a: any, b?: any): (params: any) => string {
  const handler = b ?? a;
  return (params) => (handler(params, new Out<any>()) as Reply).text();
}

const user = route<{ Params: { id: string } }>("/u/:id", (params, reply) => reply.send(params.id));
const made = route<{ Reply: { 201: number } }>("/m", { note: "x" }, (_, reply) => reply.code(201).send(7));
const late = route("/l", (_, reply) => { reply.send(); return reply.send("late"); });

[user({ id: "u1" }), made(undefined), late(undefined).slice(4)].join("|");
