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

func executePurchase(client *httpclient.Client, readyIP string, roundNumber int, now time.Time) (purchaseResult, error) {
	var result purchaseResult

	drawDate := datekst.NextSaturdayKst(now)
	payLimitDate := datekst.AddYearsAndDays(drawDate, 1, 1)

	games := make([]gameSelection, 0, constants.GamesPerPurchase)
	for i := 0; i < constants.GamesPerPurchase; i++ {
		games = append(games, gameSelection{GenType: "0", ArrGameChoiceNum: nil, Alpabet: "ABCDEFGHIJKLMNOPQRSTUVWXYZ"[i : i+1]})
	}
	gamesJSON, err := json.Marshal(games)
	if err != nil {
		return result, err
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
	if err != nil {
		return result, err
	}
	if resp.Status != 200 {
		return result, dherr.New("Purchase execution failed: "+strconv.Itoa(resp.Status), "PURCHASE_EXECUTION_FAILED")
	}
	if err := resp.JSON(&result); err != nil {
		return result, err
	}
	return result, nil
}

func formatDateWithSlashes(date string) string {
	return strings.ReplaceAll(date, "-", "/")
}

// purchaseLottery buys 5 auto-pick games for the first draw on or after now and
// returns the KRW spent: 0 when nothing was bought. It never returns an error;
// success and failure are reported via a notification.
func purchaseLottery(client *httpclient.Client, now time.Time, collector *notify.Collector) int {
	info, err := getAccountInfo(client)
	if err != nil {
		return purchaseFailure(err, collector)
	}
	roundNumber := info.CurrentRound

	readyIP, err := preparePurchase(client)
	if err != nil {
		return purchaseFailure(err, collector)
	}

	result, err := executePurchase(client, readyIP, roundNumber, now)
	if err != nil {
		return purchaseFailure(err, collector)
	}

	if result.Result.ResultCode != constants.PurchaseSuccessCode {
		if strings.TrimSpace(result.Result.ResultCode) == "" {
			collector.Add(notify.Payload{
				Type:    notify.Error,
				Title:   "로또 구매 결과 확인 필요",
				Message: "구매 결과를 확인할 수 없습니다. 다시 구매하기 전에 구매 내역을 확인해주세요.",
			})
			return 0
		}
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
