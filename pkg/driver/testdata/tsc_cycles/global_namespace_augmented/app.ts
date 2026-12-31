import express, { type NextFunction, type Request, type Response } from "./express";
import type { Request as CoreRequest } from "./core";
import "./session";
import "./passport";

const app = express();
app.use((req, res, next) => {
  req.session.id.trim();
  req.session.nope;
  req.logout(() => {});
  if (req.isAuthenticated()) req.user.name.trim();
  req.nope;
  res.locals.theme.trim();
  next();
});

function guard(req: Request<{ id: string }>, res: Response, next: NextFunction) {
  const id: number = req.session.id;
  req.params.id.trim();
  req.params.nope;
  res.req.session.id.trim();
  next();
}

function core(req: CoreRequest) {
  req.session.id.toFixed();
}

export interface Mine extends Request { mine: number }
declare const mine: Mine;
mine.session.id.trim();
mine.session.nope;

const global: Express.Request = {} as Request;
global.session.nope;
