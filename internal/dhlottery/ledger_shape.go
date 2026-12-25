package dhlottery

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/kadragon/dhlottery-worker/internal/datekst"
	"github.com/kadragon/dhlottery-worker/internal/httpclient"
)

// LedgerShapes is what emptyLedgerShapes saw over the lifetime range.
type LedgerShapes struct {
	Empty   map[string]int // structure of an empty window's body → windows with it
	Windows int            // windows queried
	Failed  int            // windows without a 200 JSON object, left out of Empty
}

// emptyLedgerShapes queries page 1 of every ledger window in [startDate, now]
// and describes the bodies that carry no rows, as the site sends them and
// before any validation. It is a diagnostic for cmd/realtest, whose log is
// public: a shape holds key names and JSON types only, never a value.
func emptyLedgerShapes(client *httpclient.Client, startDate string, now time.Time) (LedgerShapes, bool) {
	start, ok := validLedgerStart(startDate)
	if !ok {
		return LedgerShapes{}, false
	}
	shapes := LedgerShapes{Empty: map[string]int{}}
	today := datekst.FormatKstYmd(now)
	for from := start; from <= today; from = datekst.AddDaysToYmd(from, ledgerWindowDays) {
		end := min(datekst.AddDaysToYmd(from, ledgerWindowDays-1), today)
		w := ledgerWindow{strDt: compactYmd(from), endDt: compactYmd(end), perPage: 100}
		shapes.Windows++
		resp, err := w.requestPage(client, 1)
		var body map[string]json.RawMessage
		if err != nil || resp.Status != 200 || resp.JSON(&body) != nil || body == nil {
			shapes.Failed++
			continue
		}
		if shape, empty := emptyLedgerShape(body); empty {
			shapes.Empty[shape]++
		}
	}
	return shapes, true
}

// emptyLedgerShape describes a ledger body; empty=false means it has rows.
func emptyLedgerShape(body map[string]json.RawMessage) (shape string, empty bool) {
	var data map[string]json.RawMessage
	if json.Unmarshal(body["data"], &data) != nil || data == nil {
		return objectShape(body, nil), true
	}
	var rows []json.RawMessage
	if json.Unmarshal(data["list"], &rows) == nil && len(rows) > 0 {
		return "", false
	}
	return objectShape(body, map[string]string{"data": objectShape(data, nil)}), true
}

// objectShape lists an object's keys in order with their JSON types; nested
// replaces the type of the keys it holds.
func objectShape(object map[string]json.RawMessage, nested map[string]string) string {
	var fields []string
	for _, key := range slices.Sorted(maps.Keys(object)) {
		kind, ok := nested[key]
		if !ok {
			kind = jsonType(object[key])
		}
		fields = append(fields, fmt.Sprintf("%q: %s", key, kind))
	}
	return "{" + strings.Join(fields, ", ") + "}"
}

// jsonType names the JSON type of a value that already parsed.
func jsonType(raw json.RawMessage) string {
	var value any
	_ = json.Unmarshal(raw, &value) // raw came out of a successful parse
	switch v := value.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case []any:
		if len(v) == 0 {
			return "empty array"
		}
		return "array"
	case map[string]any:
		return "object"
	default:
		return "number"
	}
}
