import Container, { ContainerProps, WithChildren } from './container'
declare namespace Rule {
  export type RuleProps = { selector: string } & ContainerProps
  export { Rule_ as default }
}
declare class Rule_ extends Container {
  nodes: NonNullable<Container['nodes']>
  type: 'rule'
  parent: WithChildren | undefined
  selector: string
  constructor(defaults?: Rule.RuleProps)
}
declare class Rule extends Rule_ {}
export = Rule
