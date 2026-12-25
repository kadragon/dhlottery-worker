package dhlottery

import (
	"time"

	"github.com/kadragon/dhlottery-worker/internal/checkpoint"
	"github.com/kadragon/dhlottery-worker/internal/httpclient"
	"github.com/kadragon/dhlottery-worker/internal/notify"
)

// Client is the public facade over the DHLottery domain operations. It owns an
// HTTP client (with session cookies) and a notification collector.
type Client struct {
	http      *httpclient.Client
	collector *notify.Collector
}

// NewClient returns a Client with a fresh HTTP client and collector.
func NewClient() *Client {
	return &Client{
		http:      httpclient.New(),
		collector: &notify.Collector{},
	}
}

// Collector returns the notification collector.
func (c *Client) Collector() *notify.Collector { return c.collector }

// Login authenticates with DHLottery.
func (c *Client) Login() error { return login(c.http) }

// GetAccountInfo returns the balance and current lottery round.
func (c *Client) GetAccountInfo() (AccountInfo, error) { return getAccountInfo(c.http) }

// CheckDeposit checks the balance and initializes a charge if insufficient.
func (c *Client) CheckDeposit(requiredAmount int) (bool, error) {
	return checkDeposit(c.http, requiredAmount, c.collector)
}

// ReservePensionNextWeek reserves next week's pension 720+ ticket and returns
// the KRW spent in this run: 0 on failure and when the round was already
// reserved.
func (c *Client) ReservePensionNextWeek() int {
	return reservePensionNextWeek(c.http, c.collector)
}

// Buy purchases 5 auto-pick lottery games for the first draw on or after now
// and returns the KRW spent: 0 when nothing was bought.
func (c *Client) Buy(now time.Time) int {
	return purchaseLottery(c.http, now, c.collector)
}

// CheckWinning checks the previous week's winning results; false means the
// check failed, not that nothing was won.
func (c *Client) CheckWinning(now time.Time) ([]WinningResult, bool) {
	return checkWinning(c.http, now)
}

// AggregateLedgerIncremental computes lifetime purchase and winning totals since
// LedgerStartDate, resuming from prev (a stored checkpoint, may be nil) and
// returning the checkpoint to persist (nil when nothing settled yet or ok is
// false).
func (c *Client) AggregateLedgerIncremental(now time.Time, prev *checkpoint.Checkpoint) (LedgerSummary, *checkpoint.Checkpoint, bool) {
	return aggregateLedgerIncremental(c.http, LedgerStartDate(), now, prev)
}

// EmptyLedgerShapes describes the ledger bodies without rows over the lifetime
// range by key names and JSON types only; false means LEDGER_START_DATE is
// malformed.
func (c *Client) EmptyLedgerShapes(now time.Time) (LedgerShapes, bool) {
	return emptyLedgerShapes(c.http, LedgerStartDate(), now)
}
