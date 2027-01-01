namespace T {
  export class Node3 { name = ""; }
  export class Mesh<G = any, M = any> extends Node3 { geometry!: G; material!: M; }
  export class Light extends Node3 { power = 1; }
}
declare const n: T.Node3;
if (n instanceof T.Mesh) { n.geometry; n.power; const z: null = n; }
if (n instanceof T.Light) { n.power.toFixed(); n.geometry; }
declare const u: unknown;
if (u instanceof T.Light) { u.power.nope; }
declare const e: T.Light | string;
if (e instanceof T.Light) { e.power; } else { e.toUpperCase(); }
