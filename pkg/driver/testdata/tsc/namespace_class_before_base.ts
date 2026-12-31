// A namespace's class extends one declared after the namespace.
declare namespace Tree {
  type Child = Leaf | Branch;
  class Part extends Part_ {}
  class Leaf extends Part { type: "leaf"; text: string }
  class Branch extends Part_ { type: "branch"; nodes: Tree.Child[] }
}
declare abstract class Part_ {
  parent: Tree.Branch | undefined;
  type: string;
  clone(): this;
}
declare const b: Tree.Branch, p: Tree.Part, l: Tree.Leaf;
for (const c of b.nodes) if (c.type === "leaf") c.text.nope; else c.nodes[0].nope;
b.nodes.map(c => c.type === "leaf" ? c.nodes : c.text);
b.parent!.parent!.nope;
b.clone().nodes.nope;
p.clone().nope;
l.parent.nodes;
const leaf: Tree.Leaf = b;
const part: Tree.Part = b;
const t1: { q: 1 } = Tree.Leaf;
const t2: { q: 1 } = Part_;
new Part_();
export {};
