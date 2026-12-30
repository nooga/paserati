// expect: 3
// An interface may require what its base has optional, a generic one too.
interface Config<T> { headers?: { size: number }; data?: T }
interface Internal<T> extends Config<T> { headers: { size: number } }
interface Named { headers?: { size: number } }
interface Strict extends Named { headers: { size: number } }
function sizes(a: Internal<string>, b: Strict): number {
  return a.headers.size + b.headers.size;
}
sizes({ headers: { size: 1 } }, { headers: { size: 2 } });
