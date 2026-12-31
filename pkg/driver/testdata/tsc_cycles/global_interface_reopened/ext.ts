export {};
declare global {
  namespace Shop {
    interface Cart { add(s: string): number; me(): this }
    interface Fn { (a: string): string }
    interface Bag { [k: string]: number | boolean | string; label: string }
    interface Own { own: number; other?: string }
    interface Gen<T> { second: T; both(): [T, T] }
    type Late = Cart | Bag;
  }
}
