package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/kadragon/dhlottery-worker/internal/env"
	"github.com/kadragon/dhlottery-worker/internal/httpclient"
	"github.com/kadragon/dhlottery-worker/internal/logger"
)

// Injectable seams (overridden in tests).
var (
	doer    httpclient.Doer = &http.Client{Timeout: 30 * time.Second}
	sleepFn                 = time.Sleep
)

// Delay between attempts; len(retryDelays)+1 = total attempts.
var retryDelays = []time.Duration{500 * time.Millisecond, 1500 * time.Millisecond}

// failureEvent is the log event of a send that failed for good.
const failureEvent = "telegram_combined_send_failed"

var mdSpecialRe = regexp.MustCompile("[_*`\\[]")

type telegramMessage struct {
	ChatID    string `json:"chat_id"`
	Text      string `json:"text"`
	ParseMode string `json:"parse_mode"`
}

// escapeMarkdown escapes Telegram Markdown v1 special characters. Backslash is
// escaped first to avoid double-escaping.
func escapeMarkdown(text string) string {
	text = strings.ReplaceAll(text, `\`, `\\`)
	return mdSpecialRe.ReplaceAllString(text, `\$0`)
}

func typeEmoji(t Type) string {
	switch t {
	case Success:
		return "✅"
	case Warning:
		return "⚠️"
	case Error:
		return "❌"
	default:
		return ""
	}
}

func formatMessage(p Payload) string {
	lines := []string{
		typeEmoji(p.Type) + " *" + escapeMarkdown(p.Title) + "*",
		"",
		escapeMarkdown(p.Message),
	}
	if len(p.Details) > 0 {
		lines = append(lines, "")
		for _, kv := range p.Details {
			lines = append(lines, "- "+escapeMarkdown(kv.Key)+": "+escapeMarkdown(kv.Value))
		}
	}
	return strings.Join(lines, "\n")
}

// sendOnce reads credentials and performs a single request. A credential or
// request-build failure is returned as an error (no network call), matching the
// original where getEnv throws inside the retry loop — so missing env never
// produces a malformed outbound request.
func sendOnce(text string) (*http.Response, error) {
	botToken, err := env.Get("TELEGRAM_BOT_TOKEN")
	if err != nil {
		return nil, err
	}
	chatID, err := env.Get("TELEGRAM_CHAT_ID")
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(telegramMessage{ChatID: chatID, Text: text, ParseMode: "Markdown"})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://api.telegram.org/bot"+botToken+"/sendMessage", bytes.NewReader(body))
	if err != nil {
		return nil, httpclient.StripURL(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := doer.Do(req)
	return resp, httpclient.StripURL(err)
}

// telegramRetryAfter reads the requested delay in seconds. A missing
// delay leaves the regular retry schedule in effect.
func telegramRetryAfter(resp *http.Response) int64 {
	seconds, err := strconv.ParseInt(resp.Header.Get("Retry-After"), 10, 64)
	if err == nil && seconds > 0 {
		return seconds
	}
	var result struct {
		Parameters struct {
			RetryAfter int64 `json:"retry_after"`
		} `json:"parameters"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return 0
	}
	return max(result.Parameters.RetryAfter, 0)
}

// sendTelegramMessage posts text to the Telegram API, retrying transient
// failures. Returns true on success, false after exhausting retries or on a
// permanent error.
func sendTelegramMessage(text string) bool {
	maxAttempts := len(retryDelays) + 1
	sent := false

	httpclient.Retry(retryDelays, sleepFn, func(i int, final bool) (bool, time.Duration) {
		resp, err := sendOnce(text)
		if err != nil {
			if !final {
				logger.Warn("Telegram send failed, retrying", logger.Fields{
					logger.FieldEvent: "telegram_retry_attempt", "attempt": i + 1, logger.FieldError: err.Error(),
				})
				return true, 0
			}
			logger.Error("Failed to send Telegram notification", logger.Fields{
				logger.FieldEvent: failureEvent, logger.FieldError: err.Error(),
			})
			return false, 0
		}

		status := resp.StatusCode
		defer resp.Body.Close() //nolint:errcheck

		if status >= 200 && status < 300 {
			// A 2xx without confirmation is ambiguous. Preserve the message
			// through the workflow's failure path without resending it.
			var result struct {
				OK bool `json:"ok"`
			}
			body, err := io.ReadAll(resp.Body)
			sent = err == nil && json.Unmarshal(body, &result) == nil && result.OK
			if !sent {
				logger.Error("Telegram delivery was not confirmed", logger.Fields{
					logger.FieldEvent: failureEvent, logger.FieldStatus: status,
				})
			}
			return false, 0
		}

		if httpclient.TransientStatus(status) {
			if !final {
				var wait time.Duration
				if status == http.StatusTooManyRequests {
					const maxWaitSeconds = 10 // Same bound as the checkpoint retry.
					seconds := telegramRetryAfter(resp)
					if seconds > maxWaitSeconds {
						logger.Error("Telegram rate limit exceeds retry wait", logger.Fields{
							logger.FieldEvent: failureEvent, logger.FieldStatus: status,
						})
						return false, 0
					}
					wait = time.Duration(seconds) * time.Second
				}
				logger.Warn("Telegram API error, retrying", logger.Fields{
					logger.FieldEvent: "telegram_retry_attempt", "attempt": i + 1, logger.FieldStatus: status,
				})
				return true, wait
			}
			logger.Error("Telegram notification failed after retries", logger.Fields{
				logger.FieldEvent: "telegram_final_failure", "failureEvent": failureEvent,
				"attempts": maxAttempts, logger.FieldStatus: status,
			})
			return false, 0
		}

		// Permanent client error.
		logger.Error("Telegram API error", logger.Fields{
			logger.FieldEvent: "telegram_api_error", logger.FieldStatus: status,
		})
		return false, 0
	})
	return sent
}

// SendCombinedNotification formats multiple payloads as a single Telegram
// message separated by "---". Returns false if the send fails after all
// retries; true if sent or empty.
func SendCombinedNotification(payloads []Payload) bool {
	if len(payloads) == 0 {
		return true
	}
	return sendTelegramMessage(FormatCombined(payloads))
}

// FormatCombined renders payloads as the single combined message text,
// separated by "---".
func FormatCombined(payloads []Payload) string {
	parts := make([]string, len(payloads))
	for i, p := range payloads {
		parts[i] = formatMessage(p)
	}
	return strings.Join(parts, "\n\n---\n\n")
}
