# Archived design documents

These are the plans and research behind Clank, mostly from March 2026. Much of what they describe was built differently or never built, and most of their examples don't run: they use older syntax, such as lowercase type parameters. Nothing here is updated any more.

For the language as it is, read [SPEC.md](../../SPEC.md) and use `clank doc search`. Paths such as `plan/features/...`, `src/` and `.ts` files refer to the first implementation, which no longer exists.

| Document | Subject |
|----------|---------|
| [async-runtime.md](async-runtime.md) | Tasks and channels |
| [canonical-examples.md](canonical-examples.md) | Example programs compared with Python and TypeScript |
| [compilation-strategy.md](compilation-strategy.md) | Compiling to the stack VM |
| [compilation-target.md](compilation-target.md) | Research on WASM, LLVM and a custom VM |
| [core-syntax.md](core-syntax.md) | First syntax proposal |
| [effect-aliases.md](effect-aliases.md) | Names for sets of effects |
| [effect-subtraction.md](effect-subtraction.md) | Removing effects from a row |
| [effect-system.md](effect-system.md) | Algebraic effects and handlers |
| [for-in-syntax.md](for-in-syntax.md) | `for` expressions |
| [gc-strategy.md](gc-strategy.md) | Garbage collector (never built; Go's is used) |
| [implementation-plan.md](implementation-plan.md) | Plan for the first, TypeScript implementation |
| [interface-system.md](interface-system.md) | Interfaces and deriving |
| [language-survey.md](language-survey.md) | Survey of other languages |
| [local-deps-workspace.md](local-deps-workspace.md) | Local dependencies and workspaces (workspaces were never built) |
| [module-system.md](module-system.md) | Modules and visibility |
| [operator-precedence.md](operator-precedence.md) | Operator precedence |
| [package-management.md](package-management.md) | Package registry (never built; see [packages.md](../packages.md)) |
| [pretty-print-layer.md](pretty-print-layer.md) | Terse and verbose forms |
| [queryable-records.md](queryable-records.md) | Tags and queries on records |
| [range-literal-syntax.md](range-literal-syntax.md) | Range literals |
| [row-polymorphism.md](row-polymorphism.md) | Records with open fields |
| [shared-mutable-state.md](shared-mutable-state.md) | Refs and transactional variables |
| [stdlib-catalog.md](stdlib-catalog.md) | Planned standard library |
| [stm-runtime.md](stm-runtime.md) | Software transactional memory |
| [streaming-io.md](streaming-io.md) | Streams and lazy iterators |
| [tooling-spec.md](tooling-spec.md) | Command-line tools, including commands that were never built |
| [type-system.md](type-system.md) | Research on type systems |
| [vm-instruction-set.md](vm-instruction-set.md) | VM instructions |
| [vm-shared-state-iterators.md](vm-shared-state-iterators.md) | VM instructions for shared state and iterators |
| [workspace-orchestration.md](workspace-orchestration.md) | Building workspaces (never built) |
