import Container, { type ContainerProps } from "./container"; import Doc from "./doc";
export interface RootProps extends ContainerProps { r: 1 } export default class Root extends Container { d?: Doc; constructor(p?: RootProps) { super(); } }
declare const r: Root; r.nope; r.id.trim(); r.d!.nope; r.first!.nope; new Root({ r: 2 });
