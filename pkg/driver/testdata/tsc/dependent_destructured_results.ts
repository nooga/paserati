// Results of queries: data, error and success flags, tested directly and through consts.
type Q<T> = {
	isSuccess: false;
	data: undefined;
	error: Error;
} | {
	isSuccess: true;
	data: T;
	error: null;
};
declare function useQuery<T>(k: string): Q<T>;
export function A() { const { data: user, isSuccess: a } = useQuery<{
	name: string;
}>("u"); const { data: posts, isSuccess: b } = useQuery<string[]>("p"); const ready = a && b; if (!ready) {
	user.name;
	return null;
} return user.name + posts.map(p => p.trim()).join(); }
export function B() { const { data, error } = useQuery<number[]>("x"); if (error)
	return error.message; const n = data.length; return n + data.trim; }
export function C({ data, isSuccess }: Q<string>) { const ok = isSuccess; return ok ? data.trim() : data.trim(); }
export function D(q: Q<string>) { const { isSuccess } = q; return isSuccess ? q.data.trim() : q.error.message; }
export function E() { const { data, error, isSuccess } = useQuery<string>("x"); return isSuccess && data.trim() || error.message; }
export function G({ data, error }: Q<string>) { return error !== null ? error.message : data.trim(); }
export function H({ data, error }: Q<string>) { if (error === null) {
	data.trim();
}
else {
	error.message;
	data.trim();
} if (data === undefined) {
	error.message;
}
else {
	error.message;
} }
