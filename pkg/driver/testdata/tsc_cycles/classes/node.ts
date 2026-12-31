import Container from "./container"; import Doc from "./doc"; import Root from "./root"; import Rule from "./rule";
export default abstract class Node { parent?: Container; root(): Root { return null!; } doc(): Doc { return null!; } rule(): Rule { return null!; } id = 1 }
declare const n: Node; n.nope; n.parent!.nope; n.root().nope; n.doc().nope; n.rule().nope; n.doc().nodes[0].nope; n.rule().sel.toFixed();
