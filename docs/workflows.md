# Workflows

Five workflows for this repo. Pick the primary one per cycle.

## `code` — Implementation

The primary cycle for behavioral changes.

**Step 0: Branch** — Never commit to `main`. Create `git checkout -b <type>/<slug>` first.

**Step 1: Read docs** — Before editing, read `docs/architecture.md` (source structure) and `docs/conventions.md` (patterns). Read `docs/endpoints.md` before changing any HTTP call.

**Step 2: Sprint Contract** — Define "done" before writing code. Write concrete acceptance criteria (testable conditions, not impressions). Add to `tasks.md` (exists only during an active sprint; delete at close) or the GitHub issue labeled `task-queue`.

**Step 3: Implement** — Red → Green → Refactor (TDD). New behavior must have tests. Total statement coverage must stay ≥ 85%.

**Step 4: Verify** — Run `go test ./...`, `go vet ./...`, and `gofmt -l ./cmd ./internal` (must be empty). Fix everything before committing.

**Step 5: Evaluate** — Grade against `docs/eval-criteria.md`. All criteria must be pass or acceptable before the feature is done.

## `plan` — Spec Generation

Expand a GitHub issue labeled `task-queue` into a full design before coding.

1. Write `docs/design/{feature}.md`: goal, constraints, approach, done-when criteria.
2. Review with user. Do not proceed until approved.
3. Generate GitHub issues labeled `task-queue` from the approved spec.

Skip for trivial changes (single-file, <20 LOC, no new behavior).

## `draft` — Documentation

Write or update `docs/`. Ground every claim in current code. Never modify production code in this workflow. If the doc reveals a missing constraint, create a GitHub issue labeled `task-queue`.

## `constrain` — Architectural Enforcement

1. Write a structural test or lint rule first.
2. Run it. If existing code violates → add remediation to a GitHub issue labeled `task-queue`, don't fix inline.
3. Update `docs/architecture.md`.

## `sweep` — Garbage Collection

Run between features or when entropy is visible.

1. Run `gofmt -l ./cmd ./internal`, `go vet ./...`, and `go test ./... -coverprofile=coverage.out`.
2. Review open GitHub issues labeled `task-queue` — close completed ones, escalate stale ones.
3. Check `docs/` for staleness against current code.
4. Create GitHub issues labeled `task-queue` for new findings, carrying the `[doc]`, `[constraint]`, `[debt]`, or `[harness]` tag in each title.
5. Fix trivials inline; leave complex items for a dedicated cycle.

## Context Anxiety

Prefer context resets over compaction. When starting multi-session work, write a `handoff-{feature}.md` at the start — not after context degrades. Include:

- Current branch and last commit hash
- What's done, what's next
- Any unresolved questions or blockers
- Which files were last touched

Discard the handoff file after the sprint closes.
