import Item = require('./item')
import Container from './container'
import Document from './document'
import Root from './root'
import Rule, { RuleProps } from './rule'
declare namespace Node {
  export type ChildNode = Item.default | Rule
  export type AnyNode = Item.default | Document | Root | Rule
  export interface NodeProps { source?: string }
  export { Node_ as default }
}
declare abstract class Node_ {
  parent: Container | Document | undefined
  type: string
  root(): Root
  next(): Node.ChildNode | undefined
  constructor(defaults?: object)
}
declare class Node extends Node_ {}
export = Node
