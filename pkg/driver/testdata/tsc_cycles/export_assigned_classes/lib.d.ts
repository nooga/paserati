import Container, { ContainerProps } from './container'
import Document from './document'
import Item, { ItemProps } from './item'
import Node, { AnyNode, ChildNode } from './node'
import Root, { RootProps } from './root'
import Rule, { RuleProps } from './rule'
declare namespace lib {
  export { AnyNode, ChildNode, Container, ContainerProps, Document, Item, ItemProps, Node, Root, RootProps, Rule, RuleProps }
  export interface Plugin { name: string; Once?: (root: Root, helpers: Helpers) => void; Rule?: (rule: Rule) => void }
  export type Helpers = { lib: Lib } & Lib
  export type Lib = typeof lib
  export let parse: (css: string) => Root
  export function rule(defaults?: RuleProps): Rule
  export { lib as default }
}
declare function lib(plugins?: readonly lib.Plugin[]): { process(css: string): Root }
export = lib
