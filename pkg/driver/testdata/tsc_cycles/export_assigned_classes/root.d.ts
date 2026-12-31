import Container, { ContainerProps } from './container'
import Document from './document'
declare namespace Root {
  export interface RootProps extends ContainerProps { raws?: string }
  export { Root_ as default }
}
declare class Root_ extends Container {
  nodes: NonNullable<Container['nodes']>
  type: 'root'
  parent: Document | undefined
  constructor(defaults?: Root.RootProps)
}
declare class Root extends Root_ {}
export = Root
