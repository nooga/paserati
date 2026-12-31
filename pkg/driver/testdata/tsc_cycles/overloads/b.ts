import { back } from "./a";
export function ex(x: string): string;
export function ex(x: number): number;
export function ex(x: string | number): string | number { return back > 1 ? x : x; }
export default function d(x: string): string;
export default function d(x: number): number;
export default function d(x: any): any { return x; }
function late(x: string): string;
function late(x: number): number;
function late(x: string | number): string | number { return x; }
export { late };
