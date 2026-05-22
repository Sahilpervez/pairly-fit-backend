# Personal dev team workflow

For any task larger than a tiny one-file edit:
1. Use @atlas first for system design.
2. Then use @quill to write the implementation plan.
3. Then use @forge to implement the approved plan.
4. Then use @trace to verify, debug, and harden the result.

Always keep changes small, testable, and aligned with existing repo patterns.

For Python, Rust, Go, Tauri, and ML work:
- prefer boring, maintainable architecture
- prefer fast feedback loops
- prefer minimal dependencies unless clearly needed
- use Context7 for current docs when library behavior matters

## Frontend workflow

For any task that touches the UI or requires browser verification:
1. Use @atlas first for system design (same as above).
2. Then use @quill to write the implementation plan.
3. Then use @pixel to build or refactor React components.
4. Then use @lens to write and run Playwright E2E tests to verify the result.

Always keep components clean — no business logic inside JSX.
Every component must handle loading, loaded, and error states.
Use Context7 for current docs when library or framework behaviour matters.
