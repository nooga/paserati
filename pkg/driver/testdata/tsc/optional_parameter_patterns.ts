function f({ n }: { n: number } | undefined = { n: 1 }) { const s: string = n; }
const g = ({ n }: { n: number } | undefined = { n: 1 }) => { const s: string = n; }
class K { m({ n }: { n: number } | undefined = { n: 1 }) { const s: string = n; } }
function h({ n }: { n: number } | undefined) { }
function i({ n }: { n: number } | null = { n: 1 }) { }
function j([n]: [number] | undefined = [1]) { const s: string = n; }
const k = ([n]: number[] | undefined = [1]) => { const s: string = n; }

