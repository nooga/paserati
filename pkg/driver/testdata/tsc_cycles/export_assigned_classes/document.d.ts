import Container, { ContainerProps } from './container'
import Root from './root'
declare namespace Document {
  export interface DocumentProps extends ContainerProps { nodes?: readonly Root[] }
  export { Document_ as default }
}
declare class Document_ extends Container<Root> {
  nodes: Root[]
  type: 'document'
  parent: undefined
  constructor(defaults?: Document.DocumentProps)
}
declare class Document extends Document_ {}
export = Document
