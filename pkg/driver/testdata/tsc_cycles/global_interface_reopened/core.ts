declare global {
  namespace Shop {
    interface Cart { add(n: number): string }
    interface Fn { (a: number): number }
    interface Bag {}
    interface Own {}
    interface Gen<T> { first: T }
  }
}
export interface Shop { cart: Cart }
export interface Cart extends Shop.Cart { mine: number }
export interface Fn extends Shop.Fn { tag: string }
export interface Bag extends Shop.Bag { size: number }
export interface Own extends Shop.Own { own: number }
export interface Gen<T> extends Shop.Gen<T[]> { rest: T }
export interface Deep extends Bag { deep: boolean }
export type Both = Shop.Bag & { extra: number };
export const cart: Cart = null as any;
