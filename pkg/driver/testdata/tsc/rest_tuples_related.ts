// Rest parameters typed by tuples relate parameter by parameter.
const a: (...args: [
	string
]) => void = (p: number) => { };
const b: (...args: [
	string,
	number
]) => void = (p: string, q: string) => { };
const c: (...args: [
	string,
	number?
]) => void = (p: string, q?: number) => { };
const d: (p: number) => void = null! as (...args: [
	string
]) => void;
const e: (...args: [
	string
]) => void = (p: string, q: number) => { };
const f: (...args: [
	string
]) => void = (...q: number[]) => { };
const g: (a: string, ...args: [
	number,
	boolean
]) => void = (p: string, q: string) => { };
const h: (...args: [
	string,
	...number[]
]) => void = (p: string, q: string) => { };
const i: (...args: [
	string
]) => void = (p: string) => { };
const j: (...args: [
	string
]) => void = () => { };
