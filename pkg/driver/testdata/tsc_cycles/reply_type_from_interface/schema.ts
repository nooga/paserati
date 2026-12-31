import { App } from "./app";
import { Reply } from "./types";
export interface Schema { body?: unknown; response?: unknown; onError?: (app: App, reply: Reply) => void }
const s: Schema = { onError: (app, reply) => { reply.nope; app.nope; } };
