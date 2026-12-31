import * as core from "./core";
declare function e(): core.Express;
declare namespace e {
    interface Request<P = core.ParamsDictionary, ResBody = any, ReqBody = any, Locals extends Record<string, any> = Record<string, any>> extends core.Request<P, ResBody, ReqBody, Locals> {}
    interface Response<ResBody = any, Locals extends Record<string, any> = Record<string, any>> extends core.Response<ResBody, Locals> {}
    interface RequestHandler<P = core.ParamsDictionary, ResBody = any, ReqBody = any, Locals extends Record<string, any> = Record<string, any>> extends core.RequestHandler<P, ResBody, ReqBody, Locals> {}
    interface NextFunction extends core.NextFunction {}
    interface Application extends core.Application {}
}
export = e;
