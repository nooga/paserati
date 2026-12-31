export {};
declare global {
  namespace Express {
    interface Request { session: { id: string } }
    interface Locals { theme: string }
  }
}
