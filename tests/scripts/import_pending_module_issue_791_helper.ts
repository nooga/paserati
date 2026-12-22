// Helper of import_pending_module_issue_791.ts
// no-typecheck
// expect: undefined
globalThis.log791?.push("start");
export const v = await globalThis.gate791;
globalThis.log791?.push("end " + v);
undefined;
