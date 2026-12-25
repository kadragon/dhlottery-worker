package dhlottery

import (
	"maps"
	"slices"
	"testing"

	"github.com/kadragon/dhlottery-worker/internal/httpclient"
	"github.com/kadragon/dhlottery-worker/internal/testutil"
)

func TestEmptyLedgerShapes(t *testing.T) {
	stub := &testutil.StubDoer{Handler: testutil.Sequence( // one body per day
		testutil.JSON(`{"resultCode":"SECRET","data":{"total":0,"list":[]}}`),
		testutil.JSON(`{"resultCode":null,"data":{"total":0,"list":null,"user":{"id":"SECRET"},"tags":["SECRET"],"ok":true}}`),
		testutil.JSON(`{"data":{}}`),
		testutil.JSON(`{"data":null}`),
		testutil.JSON(`{"data":{"total":1,"list":[{"ltGdsNm":"SECRET"}]}}`),
		testutil.JSON(`<html>SECRET</html>`),
		testutil.StubResponse{Status: 302},
	)}
	client := httpclient.NewWithDoer(stub)

	got := emptyLedgerShapes(client, parseTime(t, "2026-06-08T10:00:00+09:00"))
	want := map[string]int{
		`{"data": {"list": empty array, "total": number}, "resultCode": string}`:                                      1,
		`{"data": {"list": null, "ok": boolean, "tags": array, "total": number, "user": object}, "resultCode": null}`: 1,
		`{"data": {}}`:   1,
		`{"data": null}`: 1,
	}
	if !maps.Equal(got.Empty, want) {
		t.Errorf("Empty = %v, want %v", got.Empty, want)
	}
	var days [][2]string
	for _, day := range []string{"20260601", "20260602", "20260603", "20260604", "20260605", "20260606", "20260607"} {
		days = append(days, [2]string{day, day})
	}
	if windows := windowsOf(t, stub); !slices.Equal(windows, days) {
		t.Errorf("windows = %v, want %v", windows, days)
	}
	if got.Days != 7 || got.Failed != 2 {
		t.Errorf("Days, Failed = %d, %d, want 7, 2", got.Days, got.Failed)
	}
}
