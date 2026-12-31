import Item = require('./item')
import { ItemProps } from './item'
import Node, { ChildNode, NodeProps } from './node'
import { Root } from './lib'
import Rule from './rule'
declare namespace Container {
  export type WithChildren<Child extends Node = ChildNode> = { nodes: Child[] } & (Item.default | Root | Rule)
  export interface ContainerProps extends NodeProps { nodes?: readonly Node[] }
  export { Container_ as default }
}
declare abstract class Container_<Child extends Node = ChildNode> extends Node {
  nodes: Child[] | undefined
  get first(): Child | undefined
  each(callback: (node: Child, index: number) => false | void): false | undefined
  walkRules(callback: (rule: Rule, index: number) => false | void): void
  item(p: ItemProps): Item.default
}
declare class Container<Child extends Node = ChildNode> extends Container_<Child> {}
export = Container
