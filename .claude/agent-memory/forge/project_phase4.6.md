---
name: project-phase4.6-admin-handler
description: Phase 4.6 admin handler shipped — risks and constraints to carry forward
metadata:
  type: project
---

Phase 4.6 shipped `internal/admin/handler.go` (new) and 7 additive edits to `cmd/api/main.go`. Both `go build ./...` and `go vet ./...` exit 0.

**Why:** The admin domain (service, repo, dto) already existed; the handler was the missing HTTP adapter.

**How to apply:** When touching admin routes or the `internal/admin` package in future phases, note:

1. **Risk #1 — idempotent 204 on unknown IDs**: `BanUser`/`UnbanUser`/`ResolveReport` in `repository.go` use GORM `.Update(...)` with no `RowsAffected` check. Unknown UUIDs return nil error → 204, not 404. Making it strict-404 requires adding `RowsAffected == 0 → ErrNotFound` to three repo methods. Needs explicit user opt-in.
2. **Risk #2 — dto.go status vocabulary inconsistency**: `ListReportsRequest` validate tag `oneof=open reviewed dismissed`; `ResolveReportRequest` `oneof=reviewed dismissed`; repo default `'open'`. Handler sidesteps by raw-passing `status` query param (no binding). `dto.go` cleanup needs explicit user opt-in.
3. **No in-handler role check**: the `admin` gin group already applies `RequireRole(domain.RoleAdmin)` middleware — handler must NOT add its own check (this was the always-403 bug in coach/nutritionist).
4. **Import order**: `internal/admin` sorts first among internal imports (before `internal/auth`) — enforced by goimports.
