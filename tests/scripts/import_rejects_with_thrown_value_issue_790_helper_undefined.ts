// Helper of import_rejects_with_thrown_value_issue_790.ts
// no-typecheck
// expect: undefined
if (globalThis.thrown790) throw undefined;
undefined;
