package workflow

import (
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/kadragon/dhlottery-worker/internal/checkpoint"
	"github.com/kadragon/dhlottery-worker/internal/constants"
	"github.com/kadragon/dhlottery-worker/internal/dhlottery"
	"github.com/kadragon/dhlottery-worker/internal/notify"
	"github.com/kadragon/dhlottery-worker/internal/testutil"
)

const wantSettlementTitle = "주간 결산"

type fakeClient struct {
	loginErr     error
	depositOK    bool
	depositErr   error
	collector    *notify.Collector
	depositArg   int
	buyNow       time.Time
	buySpent     int
	buyOutcome   notify.Type
	reserveSpent int
	wins         []dhlottery.WinningResult
	winsFailed   bool
	summary      dhlottery.LedgerSummary
	summaryOK    bool
	aggPrev      *checkpoint.Checkpoint
	aggPrevs     []*checkpoint.Checkpoint
	aggNext      *checkpoint.Checkpoint
	failFullScan bool // fail only calls with prev == nil
	failResume   bool
	resumed      *dhlottery.LedgerSummary

	login, checkDeposit, reserve, buy, checkWinning, aggregate int
}

// TestMain disables real gist access so no test depends on GIST_* in the
// developer's environment.
func TestMain(m *testing.M) {
	loadCheckpoint = func() *checkpoint.Checkpoint { return nil }
	saveCheckpoint = func(checkpoint.Checkpoint) {}
	saveUndelivered = func(string) {}
	os.Exit(m.Run())
}

func newFake() *fakeClient {
	return &fakeClient{depositOK: true, summaryOK: true, collector: &notify.Collector{}}
}

func (f *fakeClient) Login() error {
	f.login++
	return f.loginErr
}
func (f *fakeClient) CheckDeposit(required int) (bool, error) {
	f.checkDeposit++
	f.depositArg = required
	return f.depositOK, f.depositErr
}
func (f *fakeClient) ReservePensionNextWeek() int {
	f.reserve++
	return f.reserveSpent
}
func (f *fakeClient) Buy(now time.Time) int {
	f.buy++
	f.buyNow = now
	if f.buyOutcome != "" {
		f.collector.Add(notify.Payload{Type: f.buyOutcome, Title: "Synthetic purchase result"})
	}
	return f.buySpent
}
func (f *fakeClient) CheckWinning(time.Time) ([]dhlottery.WinningResult, bool) {
	f.checkWinning++
	return f.wins, !f.winsFailed
}
func (f *fakeClient) AggregateLedgerIncremental(_ time.Time, prev *checkpoint.Checkpoint) (dhlottery.LedgerSummary, *checkpoint.Checkpoint, bool) {
	f.aggregate++
	f.aggPrev = prev
	f.aggPrevs = append(f.aggPrevs, prev)
	if prev == nil && f.failFullScan {
		return dhlottery.LedgerSummary{}, nil, false
	}
	if prev != nil && f.failResume {
		return dhlottery.LedgerSummary{}, nil, false
	}
	if prev != nil && f.resumed != nil {
		return *f.resumed, prev, true
	}
	return f.summary, f.aggNext, f.summaryOK
}
func (f *fakeClient) Collector() *notify.Collector { return f.collector }

type sendCapture struct {
	calls    int
	payloads []notify.Payload
}

func installSend(t *testing.T, result bool) *sendCapture {
	t.Helper()
	cap := &sendCapture{}
	orig := SendCombined
	SendCombined = func(payloads []notify.Payload) bool {
		cap.calls++
		cap.payloads = payloads
		return result
	}
	t.Cleanup(func() { SendCombined = orig })
	return cap
}

func TestRunWorkflowComplete(t *testing.T) {
	cap := installSend(t, true)
	f := newFake()

	now := time.Now()
	if got := RunWorkflow(now, f); got.Failed || !got.Notified {
		t.Errorf("unexpected result %+v", got)
	}
	if !f.buyNow.Equal(now) {
		t.Errorf("Buy now = %v, want the run's %v", f.buyNow, now)
	}
	if f.login != 1 || f.checkDeposit != 1 || f.reserve != 1 || f.buy != 1 || f.checkWinning != 1 {
		t.Errorf("calls = %+v", f)
	}
	if f.depositArg != constants.WeeklyCombinedRequiredBalance {
		t.Errorf("checkDeposit required = %d, want %d", f.depositArg, constants.WeeklyCombinedRequiredBalance)
	}
	if f.aggregate != 1 {
		t.Errorf("AggregateLedgerIncremental calls = %d, want 1", f.aggregate)
	}
	// Settlement is always added now, so a combined send always fires.
	if cap.calls != 1 {
		t.Errorf("SendCombined calls = %d, want 1", cap.calls)
	}
	last := cap.payloads[len(cap.payloads)-1]
	if last.Title != wantSettlementTitle {
		t.Errorf("last payload title = %q, want 주간 결산", last.Title)
	}
}

func TestRunWorkflowSettlementAmounts(t *testing.T) {
	cap := installSend(t, true)
	f := newFake()
	f.buySpent, f.reserveSpent = 5000, 5000
	f.wins = []dhlottery.WinningResult{{PrizeAmount: 3000}, {PrizeAmount: 2000}}
	f.summary = dhlottery.LedgerSummary{CumulativePurchase: 1250000, CumulativeWinning: 2003005000}

	RunWorkflow(time.Now(), f)

	last := cap.payloads[len(cap.payloads)-1]
	want := map[string]string{
		"이번 주 구매": "10,000원",
		"지난주 당첨":  "5,000원",
		"누적 구매":   "1,250,000원",
		"누적 당첨":   "2,003,005,000원",
		"결산":      "+2,001,755,000원",
	}
	message := notify.FormatCombined([]notify.Payload{last})
	for _, kv := range last.Details {
		if w, ok := want[kv.Key]; ok {
			if kv.Value != w {
				t.Errorf("%s = %q, want %q", kv.Key, kv.Value, w)
			}
			if line := kv.Key + ": " + w; !strings.Contains(message, line) {
				t.Errorf("missing %q in settlement: %s", line, message)
			}
			delete(want, kv.Key)
		}
	}
	if len(want) != 0 {
		t.Errorf("missing settlement details: %v", want)
	}
}

func settlementDetail(p notify.Payload, key string) string {
	for _, kv := range p.Details {
		if kv.Key == key {
			return kv.Value
		}
	}
	return ""
}

// A pension reserve that spent nothing (failed or already reserved) adds
// nothing to 이번 주 구매.
func TestRunWorkflowUnspentPensionNotCounted(t *testing.T) {
	cap := installSend(t, true)
	f := newFake()
	f.buySpent = 5000

	RunWorkflow(time.Now(), f)

	last := cap.payloads[len(cap.payloads)-1]
	if got := settlementDetail(last, "이번 주 구매"); got != "5,000원" {
		t.Errorf("이번 주 구매 = %q, want 5,000원", got)
	}
}

func TestRunWorkflowSettlementLookupFailed(t *testing.T) {
	cap := installSend(t, true)
	f := newFake()
	f.summaryOK = false
	f.summary = dhlottery.LedgerSummary{CumulativePurchase: 999, CumulativeWinning: 999}

	RunWorkflow(time.Now(), f)

	last := cap.payloads[len(cap.payloads)-1]
	for _, key := range []string{"누적 구매", "누적 당첨", "결산"} {
		if got := settlementDetail(last, key); got != "조회 실패" {
			t.Errorf("%s = %q, want 조회 실패", key, got)
		}
	}
}

// A failed weekly check must not read as a week without wins, and must leave
// the lifetime totals alone.
func TestRunWorkflowWeeklyWinning(t *testing.T) {
	for name, tc := range map[string]struct {
		failed bool
		want   string
	}{
		"check failed": {true, "조회 실패"},
		"no wins":      {false, "0원"},
	} {
		t.Run(name, func(t *testing.T) {
			cap := installSend(t, true)
			f := newFake()
			f.winsFailed = tc.failed
			f.summary = dhlottery.LedgerSummary{CumulativeWinning: 1000}

			RunWorkflow(time.Now(), f)

			last := cap.payloads[len(cap.payloads)-1]
			if got := settlementDetail(last, "지난주 당첨"); got != tc.want {
				t.Errorf("지난주 당첨 = %q, want %q", got, tc.want)
			}
			if got := settlementDetail(last, "누적 당첨"); got != "1,000원" {
				t.Errorf("누적 당첨 = %q, want 1,000원", got)
			}
		})
	}
}

func TestRunWorkflowSettlementNegativeNet(t *testing.T) {
	cap := installSend(t, true)
	f := newFake()
	f.summary = dhlottery.LedgerSummary{CumulativePurchase: 240000, CumulativeWinning: 25000}

	RunWorkflow(time.Now(), f)

	last := cap.payloads[len(cap.payloads)-1]
	for _, kv := range last.Details {
		if kv.Key == "결산" && kv.Value != "-215,000원" {
			t.Errorf("결산 = %q, want -215,000원", kv.Value)
		}
	}
}

func TestRunWorkflowInsufficientDeposit(t *testing.T) {
	installSend(t, true)
	f := newFake()
	f.depositOK = false

	if got := RunWorkflow(time.Now(), f); got.Failed || !got.Notified {
		t.Errorf("unexpected result %+v", got)
	}
	if f.reserve != 0 || f.buy != 0 {
		t.Error("reserve/buy must be skipped when deposit insufficient")
	}
	if f.checkWinning != 1 {
		t.Error("checkWinning must still run")
	}
}

func TestRunWorkflowLoginError(t *testing.T) {
	cap := installSend(t, true)
	f := newFake()
	f.loginErr = errors.New("boom")

	if got := RunWorkflow(time.Now(), f); !got.Failed || !got.Notified {
		t.Errorf("login failure hidden: %+v", got)
	}
	if f.checkDeposit != 0 || f.buy != 0 || f.checkWinning != 0 {
		t.Error("login error must short-circuit the workflow")
	}
	if cap.calls != 1 {
		t.Fatalf("SendCombined calls = %d, want 1", cap.calls)
	}
	if cap.payloads[0].Type != notify.Error || cap.payloads[0].Title != "워크플로 오류" {
		t.Errorf("payload = %+v", cap.payloads[0])
	}
}

func TestRunWorkflowDepositError(t *testing.T) {
	cap := installSend(t, true)
	f := newFake()
	f.depositErr = errors.New("deposit failed")

	if got := RunWorkflow(time.Now(), f); !got.Failed || !got.Notified {
		t.Errorf("deposit error hidden: %+v", got)
	}
	if f.buy != 0 {
		t.Error("buy must be skipped after deposit error")
	}
	if f.checkWinning != 1 {
		t.Error("checkWinning must still run after deposit error")
	}
	if cap.calls != 1 {
		t.Fatalf("SendCombined calls = %d, want 1", cap.calls)
	}
	if !strings.Contains(cap.payloads[0].Message, "deposit failed") {
		t.Errorf("payload message = %q", cap.payloads[0].Message)
	}
	// Settlement is added last; the deposit error stays at index 0.
	if last := cap.payloads[len(cap.payloads)-1]; last.Title != wantSettlementTitle {
		t.Errorf("last payload title = %q, want 주간 결산", last.Title)
	}
}

func TestRunWorkflowPurchaseStatus(t *testing.T) {
	for _, outcome := range []notify.Type{notify.Error, notify.Warning, notify.Success} {
		t.Run(string(outcome), func(t *testing.T) {
			cap := installSend(t, true)
			saved := installUndelivered(t)
			f := newFake()
			f.buyOutcome = outcome
			got := RunWorkflow(time.Now(), f)
			if got.Failed != (outcome == notify.Error) || !got.Notified || len(*saved) != 0 {
				t.Errorf("result = %+v, saved=%d", got, len(*saved))
			}
			if f.buy != 1 || f.checkWinning != 1 || f.aggregate != 1 || cap.calls != 1 || len(cap.payloads) != 2 || cap.payloads[1].Title != wantSettlementTitle {
				t.Errorf("expected one purchase, settlement and delivery: %+v, %+v", f, cap)
			}
		})
	}
}

func TestRunWorkflowSendFails(t *testing.T) {
	installSend(t, false)
	f := newFake()
	f.loginErr = errors.New("login error")

	if got := RunWorkflow(time.Now(), f); !got.Failed || got.Notified {
		t.Errorf("want both failures, got %+v", got)
	}
}

func installUndelivered(t *testing.T) *[]string {
	t.Helper()
	var saved []string
	orig := saveUndelivered
	saveUndelivered = func(content string) { saved = append(saved, content) }
	t.Cleanup(func() { saveUndelivered = orig })
	return &saved
}

func TestRunWorkflowSavesUndeliveredOnSendFailure(t *testing.T) {
	t.Setenv("GITHUB_SERVER_URL", "https://github.com")
	t.Setenv("GITHUB_REPOSITORY", "owner/repo")
	t.Setenv("GITHUB_RUN_ID", "123")
	cap := installSend(t, false)
	saved := installUndelivered(t)

	now := time.Date(2026, 10, 12, 1, 0, 0, 0, time.UTC)
	f := newFake()
	f.depositErr = errors.New("deposit lookup failed")
	if got := RunWorkflow(now, f); !got.Failed || got.Notified {
		t.Errorf("saving a copy cannot clear either failure: %+v", got)
	}
	if cap.calls != 1 || len(cap.payloads) != 2 {
		t.Fatalf("expected one send with the deposit error and settlement, got %+v", cap)
	}
	if len(*saved) != 1 {
		t.Fatalf("saveUndelivered calls = %d, want 1", len(*saved))
	}
	want := "미전송 알림 — 2026-10-12 10:00 KST\n" +
		"Run: https://github.com/owner/repo/actions/runs/123\n\n" +
		notify.FormatCombined(cap.payloads)
	if got := (*saved)[0]; got != want {
		t.Errorf("content =\n%s\nwant\n%s", got, want)
	}
}

func TestRunWorkflowUndeliveredLocalRun(t *testing.T) {
	t.Setenv("GITHUB_SERVER_URL", "")
	t.Setenv("GITHUB_REPOSITORY", "")
	t.Setenv("GITHUB_RUN_ID", "")
	installSend(t, false)
	saved := installUndelivered(t)

	RunWorkflow(time.Date(2026, 10, 12, 1, 0, 0, 0, time.UTC), newFake())
	if len(*saved) != 1 || !strings.Contains((*saved)[0], "Run: (local run)\n") {
		t.Errorf("saved = %q, want a local-run marker", *saved)
	}
}

func TestRunWorkflowNoUndeliveredOnSuccess(t *testing.T) {
	installSend(t, true)
	saved := installUndelivered(t)
	if got := RunWorkflow(time.Now(), newFake()); got.Failed || !got.Notified {
		t.Errorf("unexpected result %+v", got)
	}
	if len(*saved) != 0 {
		t.Errorf("saveUndelivered calls = %d, want 0", len(*saved))
	}
}

type checkpointCapture struct {
	saved []checkpoint.Checkpoint
}

func installCheckpoint(t *testing.T, prev *checkpoint.Checkpoint) *checkpointCapture {
	t.Helper()
	t.Setenv("LEDGER_START_DATE", "20200101")
	cap := &checkpointCapture{}
	origLoad, origSave := loadCheckpoint, saveCheckpoint
	loadCheckpoint = func() *checkpoint.Checkpoint { return prev }
	saveCheckpoint = func(cp checkpoint.Checkpoint) { cap.saved = append(cap.saved, cp) }
	t.Cleanup(func() { loadCheckpoint, saveCheckpoint = origLoad, origSave })
	return cap
}

// midMonth is a run outside the monthly forced-rescan window (KST day > 7),
// so the stored checkpoint is loaded.
var midMonth = time.Date(2026, 10, 12, 1, 0, 0, 0, time.UTC)

func TestRunWorkflowCheckpointSavedOnSuccess(t *testing.T) {
	installSend(t, true)
	prev := &checkpoint.Checkpoint{Start: "2020-01-01", Through: "2026-04-27", Purchase: 1000}
	next := &checkpoint.Checkpoint{Start: "2020-01-01", Through: "2026-05-04", Purchase: 2000}
	cap := installCheckpoint(t, prev)
	f := newFake()
	f.aggNext = next

	RunWorkflow(midMonth, f)

	if f.aggPrev != prev {
		t.Errorf("AggregateLedgerIncremental prev = %+v, want loaded checkpoint", f.aggPrev)
	}
	if len(cap.saved) != 1 || cap.saved[0] != *next {
		t.Errorf("saved = %+v, want [%+v]", cap.saved, *next)
	}
}

func TestRunWorkflowCheckpointNotSaved(t *testing.T) {
	prev := &checkpoint.Checkpoint{Start: "2020-01-01", Through: "2026-05-04", Purchase: 2000}
	cases := map[string]func(f *fakeClient){
		"aggregation failed": func(f *fakeClient) {
			f.summaryOK = false
			f.aggNext = &checkpoint.Checkpoint{Through: "2026-05-11"}
		},
		"nothing settled": func(f *fakeClient) { f.aggNext = nil },
		"unchanged":       func(f *fakeClient) { cp := *prev; f.aggNext = &cp },
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			installSend(t, true)
			cap := installCheckpoint(t, prev)
			f := newFake()
			setup(f)

			RunWorkflow(midMonth, f)

			if len(cap.saved) != 0 {
				t.Errorf("saved = %+v, want none", cap.saved)
			}
		})
	}
}

func TestRunWorkflowFirstCheckpointSaved(t *testing.T) {
	send := installSend(t, true)
	cap := installCheckpoint(t, nil)
	f := newFake()
	f.aggNext = &checkpoint.Checkpoint{Start: "2020-01-01", Through: "2026-05-04"}
	f.summary = dhlottery.LedgerSummary{CumulativePurchase: 1000}

	RunWorkflow(midMonth, f)

	if len(cap.saved) != 1 || cap.saved[0] != *f.aggNext {
		t.Errorf("saved = %+v, want [%+v]", cap.saved, *f.aggNext)
	}
	last := send.payloads[len(send.payloads)-1]
	if got := settlementDetail(last, "누적 구매"); got != "1,000원" {
		t.Errorf("누적 구매 = %q, want 1,000원", got)
	}
}

var firstMonday = time.Date(2026, 10, 5, 1, 0, 0, 0, time.UTC)

func TestRunWorkflowForcedRescan(t *testing.T) {
	cases := map[string]struct {
		now    time.Time
		forced bool
	}{
		"first Monday":           {firstMonday, true},
		"KST day 7 late evening": {time.Date(2026, 10, 7, 14, 0, 0, 0, time.UTC), true},
		"KST day 8 (UTC day 7)":  {time.Date(2026, 10, 7, 15, 30, 0, 0, time.UTC), false},
		"mid month":              {midMonth, false},
	}
	prev := &checkpoint.Checkpoint{Start: "2020-01-01", Through: "2026-08-31", Purchase: 2000}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			installSend(t, true)
			cap := installCheckpoint(t, prev)
			f := newFake()
			unchanged := *prev
			f.aggNext = &unchanged
			grown := checkpoint.Checkpoint{Start: prev.Start, Through: "2026-09-07", Purchase: 3000}
			if tc.forced {
				f.aggNext = &grown
			}

			RunWorkflow(tc.now, f)

			if tc.forced {
				if len(f.aggPrevs) != 1 || f.aggPrevs[0] != nil {
					t.Errorf("aggregate prevs = %v, want one full scan (prev=nil)", f.aggPrevs)
				}
				if len(cap.saved) != 1 || cap.saved[0] != grown {
					t.Errorf("saved = %+v, want the full-scan checkpoint written", cap.saved)
				}
				return
			}
			if len(f.aggPrevs) != 1 || f.aggPrevs[0] != prev {
				t.Errorf("aggregate prevs = %v, want one resume from the stored checkpoint", f.aggPrevs)
			}
			if len(cap.saved) != 0 {
				t.Errorf("saved = %+v, want none for an unchanged checkpoint", cap.saved)
			}
		})
	}
}

func TestRunWorkflowForcedRescanFallsBackToResume(t *testing.T) {
	installSend(t, true)
	prev := &checkpoint.Checkpoint{Start: "2020-01-01", Through: "2026-08-31", Purchase: 2000}
	installCheckpoint(t, prev)
	f := newFake()
	f.failFullScan = true
	f.summary = dhlottery.LedgerSummary{CumulativePurchase: 3000}

	summary, ok := aggregateLedger(f, firstMonday)

	if !ok || summary.CumulativePurchase != 3000 {
		t.Errorf("aggregateLedger = %+v, %v; want the resumed totals", summary, ok)
	}
	if len(f.aggPrevs) != 2 || f.aggPrevs[0] != nil || f.aggPrevs[1] != prev {
		t.Errorf("aggregate prevs = %v, want [nil (full scan), stored checkpoint]", f.aggPrevs)
	}
}

func TestRunWorkflowCheckpointNotSavedWhenTotalsShrink(t *testing.T) {
	prev := &checkpoint.Checkpoint{Start: "2020-01-01", Through: "2026-08-31", Purchase: 2000, Winning: 500}
	cases := map[string]struct {
		next   *checkpoint.Checkpoint
		shrank []any // totals the warning names; nil means the checkpoint is saved
	}{
		"purchase shrank":    {&checkpoint.Checkpoint{Start: "2020-01-01", Through: "2026-09-07", Purchase: 1000, Winning: 500}, []any{"purchase"}},
		"winning shrank":     {&checkpoint.Checkpoint{Start: "2020-01-01", Through: "2026-09-07", Purchase: 3000, Winning: 0}, []any{"winning"}},
		"both shrank":        {&checkpoint.Checkpoint{Start: "2020-01-01", Through: "2026-09-07", Purchase: 1000, Winning: 0}, []any{"purchase", "winning"}},
		"grew":               {&checkpoint.Checkpoint{Start: "2020-01-01", Through: "2026-09-07", Purchase: 3000, Winning: 500}, nil},
		"start date changed": {&checkpoint.Checkpoint{Start: "2026-01-01", Through: "2026-09-07", Purchase: 100}, nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			installSend(t, true)
			cap := installCheckpoint(t, prev)
			logs := testutil.CaptureLogs(t)
			f := newFake()
			f.aggNext = tc.next

			RunWorkflow(firstMonday, f)

			if got, want := len(cap.saved) == 1, tc.shrank == nil; got != want {
				t.Errorf("saved = %+v, want save=%v", cap.saved, want)
			}
			// Run logs are public: whole entries are compared so no amount can slip in.
			want := []map[string]any{{
				"level": "info", "message": "Monthly forced full ledger rescan; checkpoint not resumed",
				"event": "checkpoint_forced_rescan",
			}}
			if tc.shrank != nil {
				want = append(want, map[string]any{
					"level": "warn", "message": "Ledger checkpoint totals shrank; keeping the stored checkpoint",
					"event": "checkpoint_drift", "prevThrough": "2026-08-31", "nextThrough": "2026-09-07",
					"shrank": tc.shrank,
				})
			}
			if got := logs.Entries(t); !reflect.DeepEqual(got, want) {
				t.Errorf("entries = %v, want %v", got, want)
			}
		})
	}
}

func TestInvalidCheckpointCannotBlockReplacement(t *testing.T) {
	prev := &checkpoint.Checkpoint{Start: "2020-01-01", Through: "invalid", Purchase: 9000}
	cp := installCheckpoint(t, prev)
	f := newFake()
	f.aggNext = &checkpoint.Checkpoint{Start: prev.Start, Through: "2026-09-07", Purchase: 5000}
	if _, ok := aggregateLedger(f, midMonth); !ok || len(cp.saved) != 1 || cp.saved[0] != *f.aggNext {
		t.Errorf("ok=%t saved=%v, want replacement after full scan", ok, cp.saved)
	}
}

func TestForcedRescanDoesNotRetryInvalidCheckpoint(t *testing.T) {
	installCheckpoint(t, &checkpoint.Checkpoint{Start: "2021-01-01", Through: "2026-08-24"})
	f := newFake()
	f.failFullScan = true
	if _, ok := aggregateLedger(f, firstMonday); ok || f.aggregate != 1 {
		t.Errorf("ok=%t scans=%d, want a single failed scan", ok, f.aggregate)
	}
}

func TestForcedRescanDoesNotReportShrinkingTotals(t *testing.T) {
	for name, next := range map[string]*checkpoint.Checkpoint{
		"short":         {Start: "2020-01-01", Through: "2026-08-31", Purchase: 1000},
		"empty":         nil,
		"compact start": {Start: "2020-01-01", Through: "2026-08-31", Purchase: 1000},
	} {
		t.Run(name, func(t *testing.T) {
			send := installSend(t, true)
			prev := &checkpoint.Checkpoint{Start: "2020-01-01", Through: "2026-08-24", Purchase: 2000}
			if name == "compact start" {
				prev.Start = "20200101"
			}
			cp := installCheckpoint(t, prev)
			f := newFake()
			f.aggNext = next
			f.failResume = true
			// Recent orders can hide a short settled range in the overall total.
			f.summary.CumulativePurchase = 10000
			RunWorkflow(firstMonday, f)
			last := send.payloads[len(send.payloads)-1]
			if got := settlementDetail(last, "누적 구매"); got != lookupFailed || len(cp.saved) != 0 {
				t.Errorf("reported %q, saved %v, want lookup failure and no write", got, cp.saved)
			}
		})
	}
}

func TestForcedRescanSkipsUnchangedVersionedCheckpoint(t *testing.T) {
	// Load returns the schema version, but the aggregator leaves it to Save.
	prev := &checkpoint.Checkpoint{Version: 1, Start: "2020-01-01", Through: "2026-08-31", Purchase: 5000}
	cp := installCheckpoint(t, prev)
	f := newFake()
	f.aggNext = &checkpoint.Checkpoint{Start: prev.Start, Through: prev.Through, Purchase: prev.Purchase}
	if _, ok := aggregateLedger(f, firstMonday); !ok || len(cp.saved) != 0 {
		t.Errorf("ok=%t saved=%v, want no rewrite of identical totals", ok, cp.saved)
	}
}

func TestForcedRescanRecoversFromShortRead(t *testing.T) {
	prev := &checkpoint.Checkpoint{Start: "2020-01-01", Through: "2026-08-24", Purchase: 5000}
	cp := installCheckpoint(t, prev)
	f := newFake()
	f.aggNext = &checkpoint.Checkpoint{Start: prev.Start, Through: "2026-08-31", Purchase: 1000}
	f.summary.CumulativePurchase = 2000
	f.resumed = &dhlottery.LedgerSummary{CumulativePurchase: 6000}
	got, ok := aggregateLedger(f, firstMonday)
	if !ok || got != *f.resumed || len(cp.saved) != 0 {
		t.Errorf("got %+v ok=%v saved=%v, want resumed totals and stored checkpoint", got, ok, cp.saved)
	}
	if len(f.aggPrevs) != 2 || f.aggPrevs[0] != nil || f.aggPrevs[1] != prev {
		t.Errorf("scans = %v, want full scan then resume", f.aggPrevs)
	}
}
