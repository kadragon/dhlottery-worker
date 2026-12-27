// Package checkpoint persists the lifetime ledger aggregate in a secret GitHub
// gist so each weekly run only queries the ledger since the last settled date.
//
// Every operation is non-fatal: an unconfigured, unreachable, or corrupt gist
// yields nil from Load (the caller falls back to a full ledger scan), and a
// failed Save only logs.
package checkpoint

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/kadragon/dhlottery-worker/internal/env"
	"github.com/kadragon/dhlottery-worker/internal/httpclient"
	"github.com/kadragon/dhlottery-worker/internal/logger"
)

// Checkpoint is the settled lifetime aggregate over [Start, Through]
// (dates as YYYY-MM-DD).
type Checkpoint struct {
	Version  int    `json:"version"`
	Start    string `json:"start"`
	Through  string `json:"through"`
	Purchase int    `json:"purchase"`
	Winning  int    `json:"winning"`
}

// schemaVersion identifies the aggregation rules a checkpoint was computed
// under. Bump it whenever those rules change: Load rejects any other version,
// so the next run rescans the full ledger and re-saves under the new rules.
const schemaVersion = 1

// fileName is the gist file holding the checkpoint JSON.
const fileName = "ledger-checkpoint.json"

// undeliveredFileName is the gist file holding the last notification that
// Telegram failed to deliver.
const undeliveredFileName = "undelivered-notification.md"

// gistsURL is the GitHub REST gists endpoint
// (https://docs.github.com/en/rest/gists/gists).
const gistsURL = "https://api.github.com/gists/"

// Injectable seams (overridden in tests).
var (
	doer  httpclient.Doer = &http.Client{Timeout: 30 * time.Second}
	sleep                 = time.Sleep
	now                   = time.Now
)

// retryDelay is the backoff before the single retry of a transient failure.
const retryDelay = 500 * time.Millisecond

// maxRateLimitWait caps how long a rate-limited request waits for its retry;
// a longer server-requested wait skips the retry instead of stalling the run.
const maxRateLimitWait = 10 * time.Second

// resetBuffer is added to a wait derived from x-ratelimit-reset.
const resetBuffer = time.Second

type gistFile struct {
	Content string `json:"content"`
}

type gistPayload struct {
	Files map[string]gistFile `json:"files"`
}

// gist is the secret gist that holds the files, with the token to reach it.
type gist struct {
	token, id string
}

// configuredGist returns the gist named by GIST_TOKEN and GIST_ID; ok is false
// when either is unset, meaning checkpointing is disabled.
func configuredGist() (g gist, ok bool) {
	token, tokenErr := env.Get("GIST_TOKEN")
	id, idErr := env.Get("GIST_ID")
	if tokenErr != nil || idErr != nil {
		return gist{}, false
	}
	return gist{token: token, id: id}, true
}

// Configured reports whether a gist is set up, so a caller can tell a disabled
// checkpoint from one that failed to load: Load returns nil for both.
func Configured() bool {
	_, ok := configuredGist()
	return ok
}

// requestWithRetry sends the request, retrying once on a transport error, an
// httpclient.TransientStatus, or a GitHub rate limit, so one blip neither
// forces a full rescan (Load) nor drops a checkpoint advance (Save). The retry
// waits retryDelay, or the rate-limit wait GitHub asks for when that is at
// most maxRateLimitWait; a longer one is not retried (the second attempt
// would fail the same way).
func (g gist) requestWithRetry(method string, body []byte) (status int, data []byte, err error) {
	httpclient.Retry([]time.Duration{retryDelay}, sleep, func(_ int, final bool) (bool, time.Duration) {
		var resp *http.Response
		resp, err = g.request(method, body)
		if err == nil {
			defer func() { _ = resp.Body.Close() }()
			status = resp.StatusCode
			// Do returns after the headers. A read failure is still a transport
			// error, but invalid JSON in a complete response is not retryable.
			if method == http.MethodGet && status == http.StatusOK {
				data, err = io.ReadAll(resp.Body)
				err = httpclient.StripURL(err)
			}
		}
		var wait time.Duration
		if err == nil {
			var limited bool
			wait, limited = rateLimitWait(resp)
			if !limited && !httpclient.TransientStatus(resp.StatusCode) {
				return false, 0
			}
			if wait > maxRateLimitWait {
				logger.Warn("Ledger checkpoint rate limited beyond retry cap", logger.Fields{
					logger.FieldEvent: "checkpoint_rate_limited", "method": method,
					logger.FieldStatus: resp.StatusCode, "wait": wait.String(),
				})
				return false, 0
			}
		}
		if final {
			return false, 0
		}
		fields := logger.Fields{logger.FieldEvent: "checkpoint_retry", "method": method}
		if err != nil {
			fields[logger.FieldError] = err.Error()
		} else {
			fields[logger.FieldStatus] = status
		}
		logger.Warn("Ledger checkpoint request failed, retrying", fields)
		return true, wait
	})
	return status, data, err
}

// rateLimitWait reports whether resp is a GitHub rate-limit response (429, or
// 403 carrying rate-limit headers; a bare 403 is a permission error) and how
// long GitHub asks to wait: Retry-After seconds, else the time until
// x-ratelimit-reset (plus resetBuffer) when x-ratelimit-remaining is 0. A
// zero wait means none was given. An exhausted limit with no parseable reset
// is reported as not rate limited, so a 403 is not retried. See https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api.
func rateLimitWait(resp *http.Response) (time.Duration, bool) {
	if resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode != http.StatusForbidden {
		return 0, false
	}
	if secs, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil {
		return time.Duration(secs) * time.Second, true
	}
	if resp.Header.Get("X-Ratelimit-Remaining") == "0" {
		reset, err := strconv.ParseInt(resp.Header.Get("X-Ratelimit-Reset"), 10, 64)
		if err != nil {
			// Exhausted with no known reset: an early retry cannot succeed.
			return 0, false
		}
		// The buffer absorbs sub-second truncation and runner clock skew.
		return max(time.Unix(reset, 0).Sub(now()), 0) + resetBuffer, true
	}
	return 0, resp.StatusCode == http.StatusTooManyRequests
}

func (g gist) request(method string, body []byte) (*http.Response, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, gistsURL+g.id, reader)
	if err != nil {
		return nil, httpclient.StripURL(err)
	}
	req.Header.Set("Authorization", "Bearer "+g.token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "dhlottery-worker") // GitHub asks for an identifying UA
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := doer.Do(req)
	return resp, httpclient.StripURL(err) // the URL embeds the secret gist ID
}

// Load reads the checkpoint from the gist. It returns nil when checkpointing
// is unconfigured or on any fetch/parse error; the caller then does a full scan.
func Load() *Checkpoint {
	g, ok := configuredGist()
	if !ok {
		logger.Info("Ledger checkpoint disabled (GIST_TOKEN/GIST_ID unset)", logger.Fields{
			logger.FieldEvent: "checkpoint_disabled",
		})
		return nil
	}
	cp, failure := g.readCheckpoint()
	if failure != nil {
		failure[logger.FieldEvent] = "checkpoint_load_failed"
		logger.Warn("Ledger checkpoint load failed; falling back to full scan", failure)
		return nil
	}
	return cp
}

// readCheckpoint fetches and decodes the checkpoint file. It returns the failure
// as log fields, or nil on success.
func (g gist) readCheckpoint() (*Checkpoint, logger.Fields) {
	status, data, err := g.requestWithRetry(http.MethodGet, nil)
	if err != nil {
		return nil, errorFields(err)
	}
	if status != http.StatusOK {
		return nil, logger.Fields{logger.FieldStatus: status}
	}

	var payload gistPayload
	if err := json.NewDecoder(bytes.NewReader(data)).Decode(&payload); err != nil {
		return nil, errorFields(err)
	}
	file, found := payload.Files[fileName]
	if !found {
		return nil, errorFields(errors.New("gist file " + fileName + " not found"))
	}
	// Both totals must be present. Resuming with an implicit zero would
	// skip every order through the checkpoint date.
	var cp struct {
		Version  int    `json:"version"`
		Start    string `json:"start"`
		Through  string `json:"through"`
		Purchase *int   `json:"purchase"`
		Winning  *int   `json:"winning"`
	}
	if err := json.Unmarshal([]byte(file.Content), &cp); err != nil {
		return nil, errorFields(httpclient.StripJSONValue(err)) // the value can be a total
	}
	if cp.Version != schemaVersion {
		return nil, errorFields(fmt.Errorf("checkpoint schema version %d, want %d", cp.Version, schemaVersion))
	}
	if cp.Purchase == nil || cp.Winning == nil {
		return nil, errorFields(errors.New("checkpoint missing purchase or winning total"))
	}
	return &Checkpoint{
		Version: cp.Version, Start: cp.Start, Through: cp.Through,
		Purchase: *cp.Purchase, Winning: *cp.Winning,
	}, nil
}

func errorFields(err error) logger.Fields {
	return logger.Fields{logger.FieldError: err.Error()}
}

// saveFailed logs a non-fatal save failure.
func saveFailed(fields logger.Fields) {
	fields[logger.FieldEvent] = "checkpoint_save_failed"
	logger.Error("Ledger checkpoint save failed (non-fatal)", fields)
}

// Save writes cp to the gist. It does nothing when the gist is unconfigured,
// which Load has already logged. A failure is only logged: the next run
// computes the same totals from the older checkpoint.
func Save(cp Checkpoint) {
	g, ok := configuredGist()
	if !ok {
		return
	}

	cp.Version = schemaVersion
	content, err := json.Marshal(cp)
	if err != nil {
		saveFailed(errorFields(err))
		return
	}
	if failure := g.writeFile(fileName, string(content)); failure != nil {
		saveFailed(failure)
		return
	}
	logger.Info("Ledger checkpoint saved", logger.Fields{
		logger.FieldEvent: "checkpoint_saved", "through": cp.Through,
	})
}

// SaveUndelivered overwrites the gist's undelivered-notification file with
// content, so a notification Telegram failed to deliver is kept somewhere
// private (this repo's run logs are public). An unconfigured gist or a failure
// is only logged, never with the content.
func SaveUndelivered(content string) {
	g, ok := configuredGist()
	if !ok {
		logger.Warn("Undelivered notification not saved (GIST_TOKEN/GIST_ID unset)", logger.Fields{
			logger.FieldEvent: "undelivered_save_skipped",
		})
		return
	}
	if failure := g.writeFile(undeliveredFileName, content); failure != nil {
		failure[logger.FieldEvent] = "undelivered_save_failed"
		logger.Error("Undelivered notification save failed (non-fatal)", failure)
		return
	}
	logger.Info("Undelivered notification saved to gist", logger.Fields{
		logger.FieldEvent: "undelivered_saved", "file": undeliveredFileName,
	})
}

// writeFile overwrites one gist file; a PATCH leaves the gist's other files
// intact. It returns the failure as log fields, or nil on success.
func (g gist) writeFile(name, content string) logger.Fields {
	body, err := json.Marshal(gistPayload{Files: map[string]gistFile{name: {Content: content}}})
	if err != nil {
		return errorFields(err)
	}
	status, _, err := g.requestWithRetry(http.MethodPatch, body)
	if err != nil {
		return errorFields(err)
	}
	if status < 200 || status >= 300 {
		return logger.Fields{logger.FieldStatus: status}
	}
	return nil
}
