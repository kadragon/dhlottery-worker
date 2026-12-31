// Package workflow orchestrates the end-to-end DHLottery run.
//
// It is non-throwing by design: non-critical failures are collected and
// reported as a single notification rather than aborting the run.
package workflow

import (
	"slices"
	"time"

	"github.com/kadragon/dhlottery-worker/internal/checkpoint"
	"github.com/kadragon/dhlottery-worker/internal/constants"
	"github.com/kadragon/dhlottery-worker/internal/datekst"
	"github.com/kadragon/dhlottery-worker/internal/dhlottery"
	"github.com/kadragon/dhlottery-worker/internal/env"
	"github.com/kadragon/dhlottery-worker/internal/format"
	"github.com/kadragon/dhlottery-worker/internal/logger"
	"github.com/kadragon/dhlottery-worker/internal/notify"
)

// Client is the surface RunWorkflow needs. *dhlottery.Client satisfies it.
type Client interface {
	Login() error
	CheckDeposit(requiredAmount int) (bool, error)
	ReservePensionNextWeek() int
	Buy(now time.Time) int
	CheckWinning(now time.Time) ([]dhlottery.WinningResult, bool)
	AggregateLedgerIncremental(now time.Time, prev *checkpoint.Checkpoint) (dhlottery.LedgerSummary, *checkpoint.Checkpoint, bool)
	Collector() *notify.Collector
}

// SendCombined is the delivery seam (overridable in tests).
var SendCombined = notify.SendCombinedNotification

// Gist persistence seams (overridable in tests).
var (
	loadCheckpoint  = checkpoint.Load
	saveCheckpoint  = checkpoint.Save
	saveUndelivered = checkpoint.SaveUndelivered
)

// lookupFailed is shown for settlement fields whose ledger lookup failed,
// instead of a misleading zero.
const lookupFailed = "조회 실패"

func workflowError(err error) notify.Payload {
	return notify.Payload{
		Type:    notify.Error,
		Title:   "워크플로 오류",
		Message: "워크플로우 실행 중 오류가 발생했습니다: " + err.Error(),
	}
}

// Result separates errors reported by the workflow from delivery of its report.
// Warning-only skips (such as an existing order) are not failures.
type Result struct {
	Failed   bool
	Notified bool
}

// RunWorkflow completes all applicable steps and sends one combined message.
func RunWorkflow(now time.Time, client Client) Result {
	collector := client.Collector()

	if err := client.Login(); err != nil {
		collector.Add(workflowError(err))
	} else {
		canPurchase, err := client.CheckDeposit(constants.WeeklyCombinedRequiredBalance)
		if err != nil {
			collector.Add(workflowError(err))
			canPurchase = false
		}

		var weeklyPurchase int
		if canPurchase {
			weeklyPurchase = client.ReservePensionNextWeek()
			weeklyPurchase += client.Buy(now)
		}

		wins, winsOK := client.CheckWinning(now)
		summary, ok := aggregateLedger(client, now)

		collector.Add(buildSettlementPayload(weeklyPurchase, sumWins(wins), winsOK, summary, ok))
	}

	// Always non-empty here: a login error or the settlement payload was added.
	payloads := collector.Payloads()
	failed := slices.ContainsFunc(payloads, func(p notify.Payload) bool { return p.Type == notify.Error })
	notified := SendCombined(payloads)
	if !notified {
		saveUndelivered(undeliveredContent(now, payloads))
	}
	return Result{Failed: failed, Notified: notified}
}

// undeliveredContent is the gist copy of a notification Telegram failed to
// deliver: when and by which run it was produced, then the message as sent.
func undeliveredContent(now time.Time, payloads []notify.Payload) string {
	return "미전송 알림 — " + datekst.FormatKstDateTime(now) + " KST\n" +
		"Run: " + runURL() + "\n\n" + notify.FormatCombined(payloads)
}

// runURL links the GitHub Actions run, or marks a local run when the
// GITHUB_* variables Actions sets are absent.
func runURL() string {
	server, serverErr := env.Get("GITHUB_SERVER_URL")
	repo, repoErr := env.Get("GITHUB_REPOSITORY")
	runID, runErr := env.Get("GITHUB_RUN_ID")
	if serverErr != nil || repoErr != nil || runErr != nil {
		return "(local run)"
	}
	return server + "/" + repo + "/actions/runs/" + runID
}

// forcedRescanLastDay is the last KST day of the month on which a run ignores
// the checkpoint and rescans the full ledger. With the weekly Monday schedule
// that is the month's first Monday, so a settled delta undercounted by a bad
// read is overwritten within a month instead of frozen in forever.
const forcedRescanLastDay = "07"

// aggregateLedger computes the lifetime totals, resuming from the stored
// checkpoint when there is one. On the monthly forced rescan it scans the full
// ledger instead, falling back to the resume if that scan fails. The advanced
// checkpoint is persisted only when the aggregation succeeded, it changed, and
// it does not shrink the stored totals; a save failure is logged by
// saveCheckpoint and never affects the settlement (Golden Rule #2).
func aggregateLedger(client Client, now time.Time) (dhlottery.LedgerSummary, bool) {
	prev := loadCheckpoint()
	// Only a usable checkpoint can seed a fallback or veto a fresh scan.
	if prev != nil && !dhlottery.CheckpointResumable(prev, now) {
		logger.Warn("Ledger checkpoint invalid; falling back to full scan", logger.Fields{
			logger.FieldEvent: "checkpoint_invalid", "start": prev.Start, "through": prev.Through,
		})
		prev = nil
	}
	var summary dhlottery.LedgerSummary
	var next *checkpoint.Checkpoint
	var ok bool
	if day := datekst.FormatKstYmd(now)[8:]; day <= forcedRescanLastDay {
		logger.Info("Monthly forced full ledger rescan; checkpoint not resumed", logger.Fields{
			logger.FieldEvent: "checkpoint_forced_rescan",
		})
		summary, next, ok = client.AggregateLedgerIncremental(now, nil)
		if ok && shrinks(prev, next) {
			// Recover the notification from the last settled range. Keep
			// that checkpoint intact until a consistent scan can replace it.
			summary, _, ok = client.AggregateLedgerIncremental(now, prev)
			return summary, ok
		}
		if !ok && prev != nil {
			summary, next, ok = client.AggregateLedgerIncremental(now, prev)
		}
	} else {
		summary, next, ok = client.AggregateLedgerIncremental(now, prev)
	}
	if ok && next != nil && checkpointChanged(prev, *next) {
		saveCheckpoint(*next)
	}
	return summary, ok
}

// checkpointChanged ignores the schema version supplied by Save after
// aggregation. Load has already validated the stored version.
func checkpointChanged(prev *checkpoint.Checkpoint, next checkpoint.Checkpoint) bool {
	if prev == nil {
		return true
	}
	next.Version = prev.Version
	return next != *prev
}

// shrinks reports (and logs) a next checkpoint whose totals fall below prev's
// for the same start date. Settled totals over a growing range never go down,
// so a drop means a window silently came back short (e.g. total=0); saving it
// would freeze the undercount in, so the stored checkpoint is kept instead.
// Run logs are public, so the entry names the totals that fell, never an amount.
func shrinks(prev, next *checkpoint.Checkpoint) bool {
	if prev == nil {
		return false
	}
	if next == nil {
		// A successful full scan without settled orders has zero settled totals.
		next = &checkpoint.Checkpoint{}
	} else if prev.Start != next.Start {
		start, err := datekst.ParseCheckpointYmd(prev.Start)
		if err != nil || start != next.Start {
			return false
		}
	}
	var shrank []string
	if next.Purchase < prev.Purchase {
		shrank = append(shrank, "purchase")
	}
	if next.Winning < prev.Winning {
		shrank = append(shrank, "winning")
	}
	if len(shrank) == 0 {
		return false
	}
	logger.Warn("Ledger checkpoint totals shrank; keeping the stored checkpoint", logger.Fields{
		logger.FieldEvent: "checkpoint_drift",
		"prevThrough":     prev.Through, "nextThrough": next.Through, "shrank": shrank,
	})
	return true
}

// sumWins totals the prize amounts of the given wins (this week's winnings).
func sumWins(wins []dhlottery.WinningResult) int {
	total := 0
	for _, w := range wins {
		total += w.PrizeAmount
	}
	return total
}

// signedCurrency formats a net amount with an explicit leading "+" when
// positive. Negative amounts already render with "-" via format.Currency.
func signedCurrency(net int) string {
	if net > 0 {
		return "+" + format.Currency(net)
	}
	return format.Currency(net)
}

// buildSettlementPayload assembles the weekly 주간 결산 summary: this week's
// purchase/winning plus lifetime cumulative totals and the signed net. When the
// weekly check (winningOK=false) or the ledger aggregation (summaryOK=false)
// failed, the fields it feeds show "조회 실패" instead of a misleading zero.
func buildSettlementPayload(weeklyPurchase, weeklyWinning int, winningOK bool, s dhlottery.LedgerSummary, summaryOK bool) notify.Payload {
	winning := lookupFailed
	if winningOK {
		winning = format.Currency(weeklyWinning)
	}
	cumPurchase, cumWinning, net := lookupFailed, lookupFailed, lookupFailed
	if summaryOK {
		cumPurchase = format.Currency(s.CumulativePurchase)
		cumWinning = format.Currency(s.CumulativeWinning)
		net = signedCurrency(s.CumulativeWinning - s.CumulativePurchase)
	}
	return notify.Payload{
		Type:  notify.Success,
		Title: "주간 결산",
		Details: []notify.KV{
			{Key: "이번 주 구매", Value: format.Currency(weeklyPurchase)},
			{Key: "지난주 당첨", Value: winning},
			{Key: "누적 구매", Value: cumPurchase},
			{Key: "누적 당첨", Value: cumWinning},
			{Key: "결산", Value: net},
		},
	}
}
