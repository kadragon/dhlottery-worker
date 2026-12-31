package dhlottery

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/kadragon/dhlottery-worker/internal/constants"
	"github.com/kadragon/dhlottery-worker/internal/datekst"
	"github.com/kadragon/dhlottery-worker/internal/dherr"
	"github.com/kadragon/dhlottery-worker/internal/format"
	"github.com/kadragon/dhlottery-worker/internal/httpclient"
	"github.com/kadragon/dhlottery-worker/internal/logger"
	"github.com/kadragon/dhlottery-worker/internal/notify"
)

const (
	buyBaseURL    = "https://ol.dhlottery.co.kr/olotto/game"
	gamePageURL   = buyBaseURL + "/game645.do"
	titleBuyFail  = "로또 구매 실패"
	detailErrCode = "오류코드"
)

func buyAjaxHeaders(contentType string) map[string]string {
	return map[string]string{
		constants.HeaderContentType:    contentType,
		"Origin":                       "https://ol.dhlottery.co.kr",
		constants.HeaderReferer:        gamePageURL,
		constants.HeaderXRequestedWith: constants.HeaderXRequestedWithValue,
	}
}

// preparePurchase makes the pre-purchase handshake and returns the server the
// purchase must name.
func preparePurchase(client *httpclient.Client) (readyIP string, err error) {
	resp, err := client.Fetch(buyBaseURL+"/egovUserReadySocket.json", httpclient.RequestOptions{
		Method:  http.MethodPost,
		Headers: buyAjaxHeaders("application/json; charset=UTF-8"),
	})
	if err != nil {
		return "", err
	}
	if resp.Status != 200 {
		return "", dherr.New("Purchase ready failed: "+strconv.Itoa(resp.Status), "PURCHASE_READY_FAILED")
	}
	var ready struct {
		IP string `json:"ready_ip"`
	}
	if err := resp.JSON(&ready); err != nil {
		return "", err
	}
	if strings.TrimSpace(ready.IP) == "" {
		return "", dherr.New("Purchase ready failed: missing ready_ip", "PURCHASE_READY_FAILED")
	}
	return ready.IP, nil
}

func executePurchase(client *httpclient.Client, readyIP string, roundNumber int, now time.Time) (purchaseResult, int, error) {
	var result purchaseResult

	drawDate := datekst.NextSaturdayKst(now)
	payLimitDate := datekst.AddYearsAndDays(drawDate, 1, 1)

	games := make([]gameSelection, 0, constants.GamesPerPurchase)
	for i := 0; i < constants.GamesPerPurchase; i++ {
		games = append(games, gameSelection{GenType: "0", ArrGameChoiceNum: nil, Alpabet: "ABCDEFGHIJKLMNOPQRSTUVWXYZ"[i : i+1]})
	}
	gamesJSON, err := json.Marshal(games)
	if err != nil {
		return result, 0, err
	}

	params := url.Values{}
	params.Set("round", strconv.Itoa(roundNumber))
	params.Set("direct", readyIP)
	params.Set("nBuyAmount", strconv.Itoa(constants.TotalPurchaseCost))
	params.Set("param", string(gamesJSON))
	params.Set("gameCnt", strconv.Itoa(constants.GamesPerPurchase))
	params.Set("saleMdaDcd", "10")
	params.Set("ROUND_DRAW_DATE", formatDateWithSlashes(drawDate))
	params.Set("WAMT_PAY_TLMT_END_DT", formatDateWithSlashes(payLimitDate))

	logger.Debug("Purchase parameters", logger.Fields{
		logger.FieldModule: "buy", "round": roundNumber, "direct": readyIP,
		"nBuyAmount": constants.TotalPurchaseCost, "gameCnt": constants.GamesPerPurchase,
	})

	resp, err := client.Fetch(buyBaseURL+"/execBuy.do", httpclient.RequestOptions{
		Method:  http.MethodPost,
		Headers: buyAjaxHeaders("application/x-www-form-urlencoded; charset=UTF-8"),
		Body:    params.Encode(),
	})
	if resp == nil {
		return result, 0, err
	}
	if err != nil || resp.Status != http.StatusOK {
		return result, resp.Status, err
	}
	err = resp.JSON(&result)
	return result, resp.Status, err
}

// Only the HTTP status and fixed labels are safe to send to Telegram.
func submissionDetails(status int, unreadable bool) []notify.KV {
	const incomplete = "응답 정보 누락"
	const unreadableReply = "응답 읽기 실패"
	reason := incomplete
	switch {
	case status == 0:
		reason = "통신 오류"
	case status != http.StatusOK:
		reason = fmt.Sprintf("HTTP %d", status)
	case unreadable:
		reason = unreadableReply
	}
	return []notify.KV{{Key: "원인", Value: reason}}
}

func formatDateWithSlashes(date string) string {
	return strings.ReplaceAll(date, "-", "/")
}

// checkLottoRound checks the full weekly sales window, including orders
// placed before Monday. Only a complete, readable ledger can clear the round.
func checkLottoRound(client *httpclient.Client, now time.Time, round int) (duplicate, ok bool) {
	today := datekst.FormatKstYmd(now)
	w := ledgerWindow{
		strDt:          compactYmd(datekst.AddDaysToYmd(today, -7)),
		endDt:          compactYmd(today),
		perPage:        50,
		beforePurchase: true,
	}
	rows, ok := w.fetchRows(client)
	if !ok {
		return false, false
	}
	for _, row := range rows {
		if row == nil {
			return false, false
		}
		product := strings.TrimSpace(row.LtGdsCd)
		if product == "" {
			return false, false
		}
		if !strings.EqualFold(product, "LO40") {
			continue
		}
		if row.LtEpsd <= 0 {
			return false, false
		}
		if row.LtEpsd == round {
			return true, true
		}
	}
	return false, true
}

// purchaseLottery buys 5 auto-pick games for the first draw on or after now and
// returns only confirmed spending. It never returns an error;
// success and failure are reported via a notification.
func purchaseLottery(client *httpclient.Client, now time.Time, collector *notify.Collector) int {
	info, err := getAccountInfo(client)
	if err != nil {
		return purchaseFailure(err, collector)
	}
	roundNumber := info.CurrentRound

	duplicate, ok := checkLottoRound(client, now, roundNumber)
	if !ok {
		collector.Add(notify.Payload{
			Type:    notify.Error,
			Title:   titleBuyFail,
			Message: fmt.Sprintf("%d회 구매 내역을 확인할 수 없어 로또 구매를 중단했습니다.", roundNumber),
		})
		return 0
	}
	if duplicate {
		collector.Add(notify.Payload{
			Type:    notify.Warning,
			Title:   "로또 구매 건너뜀",
			Message: fmt.Sprintf("%d회 로또 구매 내역이 있어 추가 구매를 건너뜁니다.", roundNumber),
		})
		return 0
	}

	readyIP, err := preparePurchase(client)
	if err != nil {
		return purchaseFailure(err, collector)
	}

	result, status, err := executePurchase(client, readyIP, roundNumber, now)
	if status != http.StatusOK || err != nil || strings.TrimSpace(result.Result.ResultCode) == "" {
		collector.Add(notify.Payload{
			Type:    notify.Error,
			Title:   "로또 구매 결과 확인 필요",
			Details: submissionDetails(status, err != nil),
			Message: fmt.Sprintf("%d회 로또 구매 결과가 불확실합니다. 재실행하지 말고 구매 내역을 확인해주세요.", roundNumber),
		})
		return 0
	}

	if result.Result.ResultCode != constants.PurchaseSuccessCode {
		collector.Add(notify.Payload{
			Type:    notify.Error,
			Title:   titleBuyFail,
			Message: result.Result.ResultMsg,
			Details: []notify.KV{{Key: detailErrCode, Value: result.Result.ResultCode}},
		})
		return 0
	}

	collector.Add(notify.Payload{
		Type:    notify.Success,
		Title:   "로또 구매 완료",
		Message: fmt.Sprintf("%d회 로또 구매를 완료했습니다.", roundNumber),
		Details: []notify.KV{
			{Key: "회차", Value: fmt.Sprintf("%d회", roundNumber)},
			{Key: "결제금액", Value: format.Currency(constants.TotalPurchaseCost)},
			{Key: "잔액", Value: format.Currency(info.Balance - constants.TotalPurchaseCost)},
		},
	})
	return constants.TotalPurchaseCost
}

// purchaseFailure reports err and returns the amount spent: always 0.
func purchaseFailure(err error, collector *notify.Collector) int {
	collector.Add(notify.Payload{
		Type:    notify.Error,
		Title:   titleBuyFail,
		Message: "구매 중 오류가 발생했습니다: " + err.Error(),
	})
	return 0
}
