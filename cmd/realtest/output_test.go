package main

import (
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/kadragon/dhlottery-worker/internal/checkpoint"
	"github.com/kadragon/dhlottery-worker/internal/dherr"
	"github.com/kadragon/dhlottery-worker/internal/dhlottery"
	"github.com/kadragon/dhlottery-worker/internal/format"
	"github.com/kadragon/dhlottery-worker/internal/notify"
)

// Every amount and account value a secretClient returns. None may be printed.
const (
	secretBalance  = 7100001
	secretPurchase = 7200002
	secretWinning  = 7300003
	secretPrize    = 7400004
	secretResumed  = 7500005
	secretText     = "SECRET-ACCOUNT-TEXT"
)

type secretClient struct {
	loginErr, accountErr error
	resumed              dhlottery.LedgerSummary
	collector            notify.Collector
}

var secretTotals = dhlottery.LedgerSummary{CumulativePurchase: secretPurchase, CumulativeWinning: secretWinning}

func (c *secretClient) Login() error { return c.loginErr }

func (c *secretClient) GetAccountInfo() (dhlottery.AccountInfo, error) {
	return dhlottery.AccountInfo{Balance: secretBalance, CurrentRound: 1206}, c.accountErr
}

func (c *secretClient) CheckWinning(time.Time) ([]dhlottery.WinningResult, bool) {
	return []dhlottery.WinningResult{{RoundNumber: 1205, Rank: 1, PrizeAmount: secretPrize, Product: secretText}}, true
}

func (c *secretClient) AggregateLedgerIncremental(_ time.Time, prev *checkpoint.Checkpoint) (dhlottery.LedgerSummary, *checkpoint.Checkpoint, bool) {
	if prev != nil {
		return c.resumed, nil, true
	}
	return secretTotals, &checkpoint.Checkpoint{Through: "2026-08-23", Purchase: secretPurchase, Winning: secretWinning}, true
}

func (c *secretClient) EmptyLedgerShapes(time.Time) dhlottery.LedgerShapes {
	return dhlottery.LedgerShapes{Empty: map[string]int{`{"data": {}}`: 1}, Days: 1}
}

func (c *secretClient) Collector() *notify.Collector {
	c.collector.Add(notify.Payload{Type: "info", Title: secretText, Message: format.Currency(secretBalance)})
	return &c.collector
}

// captureStdout returns what fn prints.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = orig }()
	fn() // prints far less than the pipe buffer holds
	_ = w.Close()
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// The workflow log is public, so realtest prints no amount and no site text.
func TestOutputHoldsNoAccountValue(t *testing.T) {
	cases := map[string]struct {
		client *secretClient
		code   int
		want   string // proves the case reached its output
	}{
		"totals match": {&secretClient{resumed: secretTotals}, 0, "[info]"},
		"totals differ": {&secretClient{resumed: dhlottery.LedgerSummary{CumulativePurchase: secretResumed, CumulativeWinning: secretWinning}},
			1, "purchase differs=true, winning differs=false"},
		"login fails":       {&secretClient{loginErr: dherr.NewAuth(secretText, "AUTH_X")}, 1, "AUTH_X"},
		"account fails":     {&secretClient{accountErr: dherr.New("Invalid balance: 7100001", "ACCOUNT_X")}, 1, "ACCOUNT_X"},
		"transport failure": {&secretClient{accountErr: errors.New(secretText)}, 1, "no error code"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			restoreVars(t)
			t.Setenv("GIST_TOKEN", "tok")
			t.Setenv("GIST_ID", "id")
			validateEnv = func() error { return nil }
			loadCheckpoint = func() *checkpoint.Checkpoint {
				return &checkpoint.Checkpoint{Start: "2020-01-01", Through: "2026-08-23", Purchase: secretPurchase, Winning: secretWinning}
			}
			newClient = func() smokeClient { return tc.client }

			var code int
			out := captureStdout(t, func() { code = run() })
			if code != tc.code || !strings.Contains(out, tc.want) {
				t.Errorf("run() = %d, want %d with %q in:\n%s", code, tc.code, tc.want, out)
			}
			plain := strings.ReplaceAll(out, ",", "")
			for _, secret := range []string{"7100001", "7200002", "7300003", "7400004", "7500005", "100001" /* net */, secretText} {
				if strings.Contains(plain, secret) {
					t.Errorf("output holds %q:\n%s", secret, out)
				}
			}
		})
	}
}
