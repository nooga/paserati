import Container, { ContainerProps, WithChildren } from './container'
declare namespace Item {
  export interface ItemProps extends ContainerProps { name: string }
  export { Item_ as default }
}
declare class Item_ extends Container {
  type: 'item'
  parent: WithChildren | undefined
  get name(): string
  set name(value: string)
  constructor(defaults?: Item.ItemProps)
}
declare class Item extends Item_ {}
export = Item
