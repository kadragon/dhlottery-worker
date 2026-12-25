package testutil

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/kadragon/dhlottery-worker/internal/logger"
)

// Logs holds what the code under test logged, at every level.
type Logs struct{ buf bytes.Buffer }

// CaptureLogs collects the log output until the test ends.
func CaptureLogs(t testing.TB) *Logs {
	t.Helper()
	l := &Logs{}
	logger.SetWriters(&l.buf, &l.buf)
	t.Cleanup(func() { logger.SetWriters(os.Stdout, os.Stderr) })
	return l
}

// String returns the raw output, for asserting that a value never reaches it.
func (l *Logs) String() string { return l.buf.String() }

// Entries decodes the output in order, without the timestamps, so a test can
// compare whole entries. Numbers are float64.
func (l *Logs) Entries(t testing.TB) []map[string]any {
	t.Helper()
	var entries []map[string]any
	for line := range strings.Lines(l.buf.String()) {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("log line is not JSON: %v: %s", err, line)
		}
		delete(entry, "timestamp")
		entries = append(entries, entry)
	}
	return entries
}
