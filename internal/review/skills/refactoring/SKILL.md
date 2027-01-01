# refactoring

List observable invariants before moving code. Preserve evaluation order, errors, resource lifetimes and external side effects. Check callers and characterization tests on both sides of the change. Keep behavioral changes separate when possible. Prefer the smallest extraction that removes demonstrated duplication.
