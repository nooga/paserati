declare global { namespace Express { interface User { name: string } interface AuthInfo {} interface Request { authInfo?: AuthInfo; logout(cb: (e: any) => void): void; isAuthenticated(): this is AuthenticatedRequest; } interface AuthenticatedRequest extends Request { user: User } } }
export function init(): void;
