package testutil

import (
	"reflect"
	"strings"
	"testing"

	"github.com/kadragon/dhlottery-worker/internal/logger"
)

func TestCaptureLogs(t *testing.T) {
	var logs *Logs
	t.Run("capture", func(t *testing.T) {
		logs = CaptureLogs(t)
		if got := logs.Entries(t); got != nil {
			t.Errorf("entries before any log = %v, want none", got)
		}
		logger.Info("hello", nil)
		logger.Error("boom", logger.Fields{logger.FieldStatus: 500})
	})
	logger.Info("logged after the capturing test ended", nil)

	want := []map[string]any{
		{"level": "info", "message": "hello"},
		{"level": "error", "message": "boom", "status": 500.0},
	}
	if got := logs.Entries(t); !reflect.DeepEqual(got, want) {
		t.Errorf("entries = %v, want %v", got, want)
	}
	if !strings.Contains(logs.String(), `"timestamp":`) {
		t.Errorf("String should be the raw output, got %q", logs.String())
	}
}
