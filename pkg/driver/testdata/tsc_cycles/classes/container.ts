import Node from "./node"; import { Root } from "./index"; import Rule from "./rule";
export interface ContainerProps { n?: Node[] } export default abstract class Container<C extends Node = Rule> extends Node { nodes: C[] = []; first?: C; each(f: (c: C) => void) {} top(): Root { return null!; } }
declare const c: Container; c.nope; c.id.trim(); c.first!.nope; c.each(x => x.nope); c.top().nope;
