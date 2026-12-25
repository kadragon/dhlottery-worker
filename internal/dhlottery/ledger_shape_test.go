package dhlottery

import (
	"maps"
	"testing"

	"github.com/kadragon/dhlottery-worker/internal/httpclient"
	"github.com/kadragon/dhlottery-worker/internal/testutil"
)

func TestEmptyLedgerShapes(t *testing.T) {
	stub := &testutil.StubDoer{Handler: testutil.Sequence( // one body per window
		testutil.JSON(`{"resultCode":"SECRET","data":{"total":0,"list":[]}}`),
		testutil.JSON(`{"resultCode":null,"data":{"total":0,"list":null,"user":{"id":"SECRET"},"tags":["SECRET"],"ok":true}}`),
		testutil.JSON(`{"data":{}}`),
		testutil.JSON(`{"data":null}`),
		testutil.JSON(`{"data":{"total":1,"list":[{"ltGdsNm":"SECRET"}]}}`),
		testutil.JSON(`<html>SECRET</html>`),
	)}
	client := httpclient.NewWithDoer(stub)

	got, ok := emptyLedgerShapes(client, "20250101", parseTime(t, "2026-06-08T10:00:00+09:00"))
	if !ok {
		t.Fatal("ok = false, want true")
	}
	want := map[string]int{
		`{"data": {"list": empty array, "total": number}, "resultCode": string}`:                                      1,
		`{"data": {"list": null, "ok": boolean, "tags": array, "total": number, "user": object}, "resultCode": null}`: 1,
		`{"data": {}}`:   1,
		`{"data": null}`: 1,
	}
	if !maps.Equal(got.Empty, want) {
		t.Errorf("Empty = %v, want %v", got.Empty, want)
	}
	windows := windowsOf(t, stub)
	if first, last := windows[0], windows[len(windows)-1]; first != [2]string{"20250101", "20250331"} || last != [2]string{"20260327", "20260608"} {
		t.Errorf("windows run from %v to %v, want the whole range", first, last)
	}
	if got.Windows != 6 || got.Failed != 1 {
		t.Errorf("Windows, Failed = %d, %d, want 6, 1", got.Windows, got.Failed)
	}
}

func TestEmptyLedgerShapesInvalidStart(t *testing.T) {
	client, stub := checkClient(testutil.JSON(`{}`))
	if _, ok := emptyLedgerShapes(client, "foo", aggNow(t)); ok || len(stub.Requests) != 0 {
		t.Errorf("ok = %v after %d requests, want false without any", ok, len(stub.Requests))
	}
}
