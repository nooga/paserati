import Container, { type ContainerProps } from "./container"; import Root from "./root";
export interface DocProps extends ContainerProps { d: 1 } class Doc_ extends Container<Root> { kind = "doc"; to(): Root { return null!; } constructor(p?: DocProps) { super(); } } export default class Doc extends Doc_ {}
declare const d: Doc; d.nope; d.id.trim(); d.first!.nope; d.first!.d!.nope; d.kind.toFixed(); new Doc({ d: 2 });
