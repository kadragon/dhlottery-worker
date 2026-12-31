# Runbook

## Prerequisites

- Go 1.26+ (`go.mod` is the single source of truth; workflows read it via `go-version-file: go.mod`)
- Enable the tracked pre-commit hook once per clone: `git config core.hooksPath .githooks` (runs gofmt / vet / test when Go files are staged)

## Commands

| Command | Purpose |
|---------|---------|
| `go build ./...` | Compile all packages |
| `go test ./...` | Run all tests |
| `go test ./... -count=1` | Run tests without the cache |
| `go test ./... -coverprofile=coverage.out` | Run with coverage profile |
| `go tool cover -func=coverage.out` | Per-function coverage report |
| `go tool cover -html=coverage.out` | HTML coverage report |
| `go vet ./...` | Static analysis |
| `gofmt -l ./cmd ./internal` | List files that are not gofmt-clean (empty = clean) |
| `gofmt -w ./cmd ./internal` | Format in place |
| `go run ./cmd/worker` | Run the workflow locally (needs env vars) |
| `DEBUG=true go run ./cmd/worker` | Run with debug-level HTTP logs |
| `go test ./internal/dhlottery/ -run TestLogin -v` | Run a focused test with output |

## Environment Variables

Required in the shell/`.env` (local) or GitHub Secrets (CI):

| Variable | Purpose |
|----------|---------|
| `USER_ID` | 동행복권 로그인 ID |
| `PASSWORD` | 동행복권 로그인 비밀번호 |
| `TELEGRAM_BOT_TOKEN` | Telegram Bot API token |
| `TELEGRAM_CHAT_ID` | Telegram chat ID for notifications |
| `DEBUG` | `true` enables debug-level structured logs (optional) |
| `LEDGER_START_DATE` | Lifetime settlement start `YYYYMMDD` (optional, default `20200101`; repo variable) |
| `GIST_TOKEN` | PAT with `gist` scope for the ledger checkpoint (optional; unset → full ledger scan every run) |
| `GIST_ID` | ID of the secret gist holding `ledger-checkpoint.json` and, after a failed Telegram send, `undelivered-notification.md` (optional, paired with `GIST_TOKEN`) |

Note: there is no built-in `.env` loader. Export the variables in your shell
(e.g. `set -a; source .env; set +a; go run ./cmd/worker`).

## Deployment

- **CI**: Push/PR to `main`/`develop` triggers `.github/workflows/ci.yml`
  (gofmt check → `go vet` → `go test` → coverage gate ≥ 85%).
- **Production**: `.github/workflows/lottery.yml` — cron `0 1 * * 1`
  (every Monday 01:00 UTC = KST 10:00), runs `go run ./cmd/worker`.
- Manual trigger available via `workflow_dispatch`.

## Ledger Checkpoint Setup (one-time, optional)

1. Create a **secret** gist with a file named `ledger-checkpoint.json` (content `{}` is fine — it is rejected as invalid and replaced after the first successful run).
2. Create a PAT with only the `gist` scope.
3. Add repo secrets `GIST_TOKEN` (the PAT) and `GIST_ID` (the gist ID from its URL).

## Purchase safety

The scheduled and manual triggers share one concurrency group across refs. An
active run finishes before another starts. This does not serialize local runs,
forks, older workflow revisions or purchases made directly on the site.

The worker checks pension reservations and the recent lotto order ledger before
submission. An existing order skips the corresponding product. An inconclusive
lookup blocks that submission. Neither check atomically claims a round, and an
accepted order may take time to appear. The optional ledger checkpoint only
covers settled history and cannot lock a round.

**Do not rerun an unconfirmed submission.** Check both order histories on the site.
A timeout, unreadable response or failed notification can follow a successful
purchase. The settlement includes only confirmed spending from this run.

## Exit Codes

`cmd/worker` exits with:

| Code | Meaning |
|------|---------|
| `0` | Notification confirmed and no error reported. Warning-only skips are allowed. |
| `2` | Telegram delivery was not confirmed, even if the workflow also reported an error. With both gist settings, the worker attempts to save `undelivered-notification.md`. |
| `1` | Invalid environment or a reported error (including login, deposit lookup, purchase or reservation) with confirmed delivery in the latter case. |

## Common Failures

| Symptom | Likely cause | Fix |
|---------|-------------|-----|
| Auth failure | Password changed or site maintenance | Update `PASSWORD` secret |
| Purchase fails | Insufficient balance or site down | Check deposit, retry next week |
| Telegram delivery unconfirmed | A 2xx response lacks `ok: true`, a request fails, or Telegram rejects the message | Check the chat and purchase history before rerunning. The worker does not resend an ambiguous 2xx. Check for `undelivered_saved` and match the gist file's run and KST time, since a previous copy can remain. Verify the bot and chat settings for repeated rejections. |
| 누적 결산 slow / `checkpoint_load_failed` or `checkpoint_disabled` in logs | Gist unset, token expired, or wrong `GIST_ID` | Verify `GIST_TOKEN` (gist scope) / `GIST_ID`; the run still falls back to a full scan |
| Wrong 누적 totals after changing `LEDGER_START_DATE` | — (checkpoint auto-invalidates on start mismatch) | None; to force a rescan, set the gist's `ledger-checkpoint.json` content to `{}` |
| realtest step 6 `❌ checkpoint load failed` / `not resumable` | Token expired, wrong `GIST_ID`, or checkpoint `start` ≠ `LEDGER_START_DATE` | Fix the secret; a start mismatch clears itself on the next weekly run |
| realtest step 6 `❌ mismatch` (resume ≠ full scan) | Checkpoint froze an undercounted delta, or a resume-seam bug | Set the gist's `ledger-checkpoint.json` to `{}` (the first-Monday forced rescan also overwrites a lower checkpoint; a lower full scan logs `checkpoint_drift` and is not saved); investigate the seam if it recurs |
| CI coverage gate fails | Total below 85% statement threshold | Add tests for uncovered paths |
| Format check fails | Code not gofmt-clean | Run `gofmt -w ./cmd ./internal` |
| `go vet` fails | Suspicious construct | Fix the reported issue |
