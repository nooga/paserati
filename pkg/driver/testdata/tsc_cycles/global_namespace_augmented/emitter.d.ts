export class EventEmitter { on(e: string, f: (...a: any[]) => void): this; emit(e: string, ...a: any[]): boolean; }
