declare global {
    namespace Express {
        // These open interfaces may be extended in an application-specific manner via declaration merging.
        interface Request {}
        interface Response {}
        interface Locals {}
        interface Application {}
    }
}
import { EventEmitter } from "./emitter";
export {};
export type Query = { [key: string]: undefined | string | string[] };
export interface NextFunction { (err?: any): void; (deferToNext: "router"): void; }
export interface ParamsDictionary { [key: string]: string; }
export interface Locals extends Express.Locals {}
export interface RequestHandler<P = ParamsDictionary, ResBody = any, ReqBody = any, LocalsObj extends Record<string, any> = Record<string, any>> {
    (req: Request<P, ResBody, ReqBody, LocalsObj>, res: Response<ResBody, LocalsObj>, next: NextFunction): void | Promise<void>;
}
export interface Request<P = ParamsDictionary, ResBody = any, ReqBody = any, LocalsObj extends Record<string, any> = Record<string, any>> extends EventEmitter, Express.Request {
    get(name: "set-cookie"): string[] | undefined;
    get(name: string): string | undefined;
    params: P; body: ReqBody; path: string; app: Application; res?: Response<ResBody, LocalsObj>;
}
export interface Response<ResBody = any, LocalsObj extends Record<string, any> = Record<string, any>, StatusCode extends number = number> extends EventEmitter, Express.Response {
    status(code: StatusCode): this; json(body?: ResBody): this; locals: LocalsObj & Locals; req: Request;
}
export interface Application<LocalsObj extends Record<string, any> = Record<string, any>> extends EventEmitter, Express.Application {
    use(...h: RequestHandler[]): this; get(path: string, ...h: RequestHandler[]): this; locals: LocalsObj & Locals;
}
export interface Express extends Application { request: Request; response: Response; }
