// Command realtest is a money-free real-server smoke test, invoked by the
// manual `.github/workflows/realtest.yml` workflow. It exercises only the
// read-only paths — login (RSA + cookie session), account info (balance +
// round JSON parse), the previous-week winning check, and the lifetime ledger
// aggregate (full scan, then a resume from the gist checkpoint when one is
// configured), and the structure of empty ledger responses — and prints the
// types of the collected notifications instead of sending them. It NEVER
// purchases lotto, reserves pension, sends Telegram, or writes the gist
// checkpoint, so it is safe to run any time.
//
// The workflow log is public: print pass/fail, counts, dates and structure
// only, never an amount, an account value or text from the site
// (TestOutputHoldsNoAccountValue).
package main

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"time"

	"github.com/kadragon/dhlottery-worker/internal/checkpoint"
	"github.com/kadragon/dhlottery-worker/internal/dherr"
	"github.com/kadragon/dhlottery-worker/internal/dhlottery"
	"github.com/kadragon/dhlottery-worker/internal/env"
	"github.com/kadragon/dhlottery-worker/internal/logger"
	"github.com/kadragon/dhlottery-worker/internal/notify"
)

type smokeClient interface {
	Login() error
	GetAccountInfo() (dhlottery.AccountInfo, error)
	CheckWinning(time.Time) ([]dhlottery.WinningResult, bool)
	AggregateLedgerIncremental(now time.Time, prev *checkpoint.Checkpoint) (dhlottery.LedgerSummary, *checkpoint.Checkpoint, bool)
	EmptyLedgerShapes(now time.Time) dhlottery.LedgerShapes
	Collector() *notify.Collector
}

// Indirected for tests.
var (
	validateEnv = env.Validate
	runChecks   = defaultRunChecks
	newClient   = func() smokeClient { return dhlottery.NewClient() }
	nowFn       = time.Now
	// Read-only toward the gist: never saves (enforced by save_ban_test.go).
	loadCheckpoint      = checkpoint.Load
	checkpointResumable = dhlottery.CheckpointResumable
)

func main() {
	os.Exit(run())
}

// run validates the environment then runs the read-only checks. Returns 1 if
// the environment is invalid, otherwise the result of the checks.
func run() int {
	logger.SetDebug(false) // debug entries hold the balance and redirect targets
	if err := validateEnv(); err != nil {
		fmt.Println("❌ env:", err)
		return 1
	}
	return runChecks()
}

// errCode names err by its code: a message can quote the site or an amount.
func errCode(err error) string {
	if code := dherr.Code(err); code != "" {
		return code
	}
	return "no error code (transport failure)"
}

func defaultRunChecks() int {
	c := newClient()

	fmt.Println("== 1) Login (RSA + cookie session) ==")
	if err := c.Login(); err != nil {
		fmt.Println("❌ login failed:", errCode(err))
		return 1
	}
	fmt.Println("✅ login ok")

	fmt.Println("\n== 2) GetAccountInfo (balance + round JSON parse) ==")
	if _, err := c.GetAccountInfo(); err != nil {
		fmt.Println("❌ account info failed:", errCode(err))
		return 1
	}
	fmt.Println("✅ balance and round parsed")

	fmt.Println("\n== 3) CheckWinning (previous week, lotto + pension) ==")
	wins, winsOK := c.CheckWinning(nowFn())
	if !winsOK {
		fmt.Println("  ❌ winning check failed")
	} else {
		fmt.Printf("✅ checked — winning rows: %d\n", len(wins))
	}

	fmt.Println("\n== 4) AggregateLedgerIncremental (production path, no checkpoint → full scan) ==")
	startDate := dhlottery.LedgerStartDate() // for the output; the ledger reads its own
	now := nowFn()
	s, next, ok := c.AggregateLedgerIncremental(now, nil)
	if !ok {
		fmt.Printf("  ❌ ledger aggregate lookup failed (start=%s)\n", startDate)
	} else {
		fmt.Printf("  ✅ full scan complete (start=%s)\n", startDate)
		if next != nil {
			fmt.Printf("  settled through=%s (checkpoint NOT saved)\n", next.Through)
		}
	}

	fmt.Println("\n== 5) Empty ledger response structure (key names and JSON types only) ==")
	printEmptyLedgerShapes(c, now)

	fmt.Println("\n== 6) Checkpoint resume (gist read-only; incremental must equal the full scan) ==")
	if code := compareResume(c, startDate, now, s, ok); code != 0 {
		return code
	}

	fmt.Println("\n== collected payloads (NOT sent) ==")
	payloads := c.Collector().Payloads()
	if len(payloads) == 0 {
		fmt.Println("(none)")
	}
	for _, p := range payloads {
		fmt.Printf("  [%s]\n", p.Type)
	}
	return 0
}

// printEmptyLedgerShapes prints how the site answers a day without orders.
func printEmptyLedgerShapes(c smokeClient, now time.Time) {
	shapes := c.EmptyLedgerShapes(now)
	fmt.Printf("  days=%d  failed=%d\n", shapes.Days, shapes.Failed)
	if len(shapes.Empty) == 0 {
		fmt.Println("  no empty day")
	}
	for _, shape := range slices.Sorted(maps.Keys(shapes.Empty)) {
		fmt.Printf("  %d empty day(s): %s\n", shapes.Empty[shape], shape)
	}
}

// compareResume replays the production resume path from the stored gist
// checkpoint and fails (1) when its lifetime totals differ from the full
// scan's, which would mean the checkpoint froze in a bad delta or the
// Through+1/settled/tail seams drop or double-count rows. It also fails when
// the gist is configured but the checkpoint cannot be loaded or would not be
// resumed (the comparison would then be a second full scan). Skips (0) when
// the gist is unconfigured or the full scan itself failed.
func compareResume(c smokeClient, startDate string, now time.Time, full dhlottery.LedgerSummary, fullOK bool) int {
	if !checkpoint.Configured() {
		fmt.Println("  ⏭️  skipped — GIST_TOKEN/GIST_ID unset")
		return 0
	}
	if !fullOK {
		fmt.Println("  ⏭️  skipped — full scan failed, nothing to compare against")
		return 0
	}
	prev := loadCheckpoint()
	if prev == nil {
		fmt.Println("  ❌ checkpoint load failed (see checkpoint_load_failed log)")
		return 1
	}
	fmt.Printf("  checkpoint start=%s through=%s\n", prev.Start, prev.Through)
	if !checkpointResumable(prev, now) {
		fmt.Printf("  ❌ checkpoint not resumable for start=%s (start mismatch or through past the settled cutoff)\n", startDate)
		return 1
	}
	inc, _, ok := c.AggregateLedgerIncremental(now, prev)
	if !ok {
		fmt.Println("  ❌ incremental aggregate lookup failed")
		return 1
	}
	if inc != full {
		fmt.Printf("  ❌ mismatch: incremental vs full scan (purchase differs=%t, winning differs=%t)\n",
			inc.CumulativePurchase != full.CumulativePurchase, inc.CumulativeWinning != full.CumulativeWinning)
		return 1
	}
	fmt.Println("  ✅ incremental totals match the full scan")
	return 0
}
