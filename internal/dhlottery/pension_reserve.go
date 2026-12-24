package dhlottery

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/kadragon/dhlottery-worker/internal/constants"
	"github.com/kadragon/dhlottery-worker/internal/datekst"
	"github.com/kadragon/dhlottery-worker/internal/dherr"
	"github.com/kadragon/dhlottery-worker/internal/format"
	"github.com/kadragon/dhlottery-worker/internal/httpclient"
	"github.com/kadragon/dhlottery-worker/internal/logger"
	"github.com/kadragon/dhlottery-worker/internal/notify"
)

const (
	elBaseURL          = "https://el.dhlottery.co.kr"
	totalGameURL       = elBaseURL + "/game/TotalGame.jsp?LottoId=LP72"
	reservePageURL     = elBaseURL + "/game/pension720/reserveGame.jsp"
	roundRemainTimeURL = elBaseURL + "/roundRemainTime.do"
	checkDepositURL    = elBaseURL + "/checkDeposit.do"
	checkMyReserveURL  = elBaseURL + "/checkMyReserve.do"
	addMyReserveURL    = elBaseURL + "/addMyReserve.do"
	// Empty frmAuto serialization accepted as-is for session-scoped queries.
	frmAutoSerialized = "ROUND=&SEL_NO=&BUY_CNT=&AUTO_SEL_SET=&SEL_CLASS=&ACCS_TYPE=01"
	ticketCount       = 5

	titlePensionFail  = "연금복권 예약 실패"
	titlePensionSkip  = "연금복권 예약 건너뜀"
	detailTargetRound = "대상회차"
)

type roundInfo struct {
	currentRound    int
	nextRound       int
	nextDrawDateDot string
}

func createAjaxHeaders(referer string) map[string]string {
	return map[string]string{
		constants.HeaderContentType:    "application/x-www-form-urlencoded; charset=UTF-8",
		constants.HeaderUserAgent:      constants.UserAgent,
		"Origin":                       elBaseURL,
		constants.HeaderReferer:        referer,
		constants.HeaderXRequestedWith: constants.HeaderXRequestedWithValue,
	}
}

func getSessionID(client *httpclient.Client) (string, error) {
	sessionID := client.Cookie("JSESSIONID")
	key := "JSESSIONID"
	if sessionID == "" {
		sessionID = client.Cookie("DHJSESSIONID")
		key = "DHJSESSIONID"
	}
	if sessionID == "" {
		return "", dherr.New("Missing session cookie for pension reserve", "PENSION_AUTH_MISSING")
	}
	logger.Debug("Using session cookie for EL encryption", logger.Fields{"cookieKey": key})
	return sessionID, nil
}

func toDotDate(ymd string) string {
	return strings.ReplaceAll(ymd, "-", ".")
}

func buildReserveFormPayload(ri roundInfo, deposit int, winDate string) string {
	v := url.Values{}
	v.Set("ROUND", strconv.Itoa(ri.currentRound))
	v.Set("reserveJo", "0")
	v.Set("repeatRoundCnt", "1")
	v.Set("totalBuyAmt", strconv.Itoa(constants.PensionReserveCost))
	v.Set("totalBuyCnt", strconv.Itoa(ticketCount))
	v.Set("moneyBalance", "0/") // trailing slash is the site's serialized format
	v.Set("couponBalance", "0/")
	v.Set("nextRound", strconv.Itoa(ri.nextRound))
	v.Set("repeatClass", "5")
	v.Set("roundBuyCnt", "1")
	v.Set("curdeposit", strconv.Itoa(deposit))
	v.Set("curpay", strconv.Itoa(constants.PensionReserveCost))
	v.Set("winDate", winDate)
	v.Set("WORKING_FLAG", "false")
	v.Set("repeatRound", "1")
	v.Set("repeatRoundHidden", ri.nextDrawDateDot)
	return v.Encode()
}

func bootstrapElSession(client *httpclient.Client) error {
	totalResp, err := client.Fetch(totalGameURL, httpclient.RequestOptions{
		Headers: map[string]string{constants.HeaderUserAgent: constants.UserAgent},
	})
	if err != nil {
		return err
	}
	if totalResp.Status != 200 {
		return dherr.New(fmt.Sprintf("Failed to load EL total game page: HTTP %d", totalResp.Status), "PENSION_BOOTSTRAP_FAILED")
	}

	reserveResp, err := client.Fetch(reservePageURL, httpclient.RequestOptions{
		Headers: map[string]string{
			constants.HeaderUserAgent: constants.UserAgent,
			constants.HeaderReferer:   totalGameURL,
		},
	})
	if err != nil {
		return err
	}
	if reserveResp.Status != 200 {
		return dherr.New(fmt.Sprintf("Failed to load EL reserve page: HTTP %d", reserveResp.Status), "PENSION_BOOTSTRAP_FAILED")
	}
	return nil
}

func fetchRoundRemainTime(client *httpclient.Client) (roundInfo, error) {
	resp, err := client.Fetch(roundRemainTimeURL, httpclient.RequestOptions{
		Method:  http.MethodPost,
		Headers: createAjaxHeaders(reservePageURL),
		Body:    frmAutoSerialized,
	})
	if err != nil {
		return roundInfo{}, err
	}
	if resp.Status != 200 {
		return roundInfo{}, dherr.New(fmt.Sprintf("Failed to fetch round remain time: HTTP %d", resp.Status), "PENSION_ROUND_FETCH_FAILED")
	}

	var data elRoundRemainTimeResponse
	if err := resp.JSON(&data); err != nil {
		return roundInfo{}, err
	}
	if data.ResultCode != "100" {
		return roundInfo{}, dherr.New(fmt.Sprintf("Round remain time API failed: %s %s", data.ResultCode, data.ResultMsg), data.ResultCode)
	}

	currentRound, err := strconv.Atoi(data.Round)
	if err != nil || currentRound <= 0 {
		return roundInfo{}, dherr.New("Invalid round value: "+data.Round, "PENSION_INVALID_ROUND")
	}

	nextDrawDate := datekst.AddDaysToYmd(data.DrawDate, 7)
	return roundInfo{
		currentRound:    currentRound,
		nextRound:       currentRound + 1, // pension draws are weekly and sequential
		nextDrawDateDot: toDotDate(nextDrawDate),
	}, nil
}

func postEncrypted(client *httpclient.Client, endpoint, plainForm, referer string, out any) error {
	sessionID, err := getSessionID(client)
	if err != nil {
		return err
	}
	encryptedQ, err := EncryptElQ(plainForm, sessionID)
	if err != nil {
		return err
	}

	resp, err := client.Fetch(endpoint, httpclient.RequestOptions{
		Method:  http.MethodPost,
		Headers: createAjaxHeaders(referer),
		Body:    url.Values{"q": {encryptedQ}}.Encode(),
	})
	if err != nil {
		return err
	}
	if resp.Status != 200 {
		return dherr.New(fmt.Sprintf("EL API request failed: HTTP %d", resp.Status), "PENSION_API_FAILED")
	}

	var enc elEncryptedResponse
	if err := resp.JSON(&enc); err != nil {
		return err
	}
	if enc.Q == "" {
		return dherr.New("EL API response is missing q payload", "PENSION_API_INVALID_RESPONSE")
	}

	decrypted, err := DecryptElQ(enc.Q, sessionID)
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(decrypted), out)
}

// verifyDeposit returns the deposit. ok=false means the reserve cannot go on
// and the reason was notified; an error (transport/crypto) is left to the
// top-level handler to notify.
func verifyDeposit(client *httpclient.Client, targetRound int, collector *notify.Collector) (deposit int, ok bool, err error) {
	var depositData elDepositResponse
	if err := postEncrypted(client, checkDepositURL, frmAutoSerialized, reservePageURL, &depositData); err != nil {
		return 0, false, err
	}

	if depositData.ResultCode != "100" {
		collector.Add(notify.Payload{
			Type:    notify.Error,
			Title:   titlePensionFail,
			Message: "연금복권 예치금 조회에 실패했습니다: " + depositData.ResultMsg,
			Details: []notify.KV{
				{Key: detailErrCode, Value: depositData.ResultCode},
				{Key: detailTargetRound, Value: fmt.Sprintf("%d회", targetRound)},
			},
		})
		return 0, false, nil
	}

	deposit, err = strconv.Atoi(depositData.Deposit)
	if err != nil {
		collector.Add(notify.Payload{
			Type:    notify.Error,
			Title:   titlePensionFail,
			Message: "연금복권 예치금 값을 파싱하지 못했습니다.",
		})
		return 0, false, nil
	}

	if deposit < constants.PensionReserveCost {
		collector.Add(notify.Payload{
			Type:    notify.Warning,
			Title:   titlePensionSkip,
			Message: "연금복권 예약에 필요한 예치금이 부족하여 예약을 건너뜁니다.",
			Details: []notify.KV{
				{Key: detailTargetRound, Value: fmt.Sprintf("%d회", targetRound)},
				{Key: "필요금액", Value: format.KoreanNumber(constants.PensionReserveCost) + "원"},
				{Key: "보유예치금", Value: format.KoreanNumber(deposit) + "원"},
			},
		})
		return 0, false, nil
	}

	return deposit, true, nil
}

// checkForDuplicates reports whether the target round is still free to
// reserve. ok and err read as in verifyDeposit.
func checkForDuplicates(client *httpclient.Client, ri roundInfo, deposit int, collector *notify.Collector) (ok bool, err error) {
	payload := buildReserveFormPayload(ri, deposit, "")
	var dupData elCheckMyReserveResponse
	if err := postEncrypted(client, checkMyReserveURL, payload, reservePageURL, &dupData); err != nil {
		return false, err
	}

	if dupData.ResultCode != "100" {
		collector.Add(notify.Payload{
			Type:    notify.Error,
			Title:   titlePensionFail,
			Message: "연금복권 중복 예약 확인에 실패했습니다: " + dupData.ResultMsg,
			Details: []notify.KV{
				{Key: detailErrCode, Value: dupData.ResultCode},
				{Key: detailTargetRound, Value: fmt.Sprintf("%d회", ri.nextRound)},
			},
		})
		return false, nil
	}

	var duplicates []string
	for _, item := range dupData.DoubleRound {
		if n, _ := strconv.Atoi(item.DoubleRound); n == ri.nextRound {
			duplicates = append(duplicates, fmt.Sprintf("%s회 %s매", item.DoubleRound, item.DoubleCnt))
		}
	}

	if len(duplicates) > 0 {
		collector.Add(notify.Payload{
			Type:    notify.Warning,
			Title:   titlePensionSkip,
			Message: fmt.Sprintf("대상 회차(%d회)가 이미 예약되어 예약을 건너뜁니다.", ri.nextRound),
			Details: []notify.KV{{Key: "중복회차", Value: strings.Join(duplicates, ", ")}},
		})
		return false, nil
	}

	return true, nil
}

// submitReservation places the reserve and returns the KRW spent: 0 when the
// site refused it, which was notified. err reads as in verifyDeposit.
func submitReservation(client *httpclient.Client, ri roundInfo, deposit int, collector *notify.Collector) (int, error) {
	payload := buildReserveFormPayload(ri, deposit, ri.nextDrawDateDot)
	var data elAddMyReserveResponse
	if err := postEncrypted(client, addMyReserveURL, payload, reservePageURL, &data); err != nil {
		return 0, err
	}

	targetRound := ri.nextRound

	if data.ResultCode != "100" {
		collector.Add(notify.Payload{
			Type:    notify.Error,
			Title:   titlePensionFail,
			Message: "연금복권 예약 요청에 실패했습니다: " + data.ResultMsg,
			Details: []notify.KV{
				{Key: detailErrCode, Value: data.ResultCode},
				{Key: detailTargetRound, Value: fmt.Sprintf("%d회", targetRound)},
			},
		})
		return 0, nil
	}

	collector.Add(notify.Payload{
		Type:    notify.Success,
		Title:   "연금복권 예약 완료",
		Message: fmt.Sprintf("%d회 연금복권 예약을 완료했습니다.", targetRound),
		Details: []notify.KV{
			{Key: detailTargetRound, Value: fmt.Sprintf("%d회", targetRound)},
			{Key: "예약금액", Value: format.KoreanNumber(constants.PensionReserveCost) + "원"},
			{Key: "예약번호", Value: data.ReserveOrderNo},
		},
	})

	return constants.PensionReserveCost, nil
}

// reservePensionNextWeek reserves next week's pension 720+ ticket and returns
// the KRW spent in this run: 0 on failure and when the round was already
// reserved. It never returns an error; every result is reported via a
// notification.
func reservePensionNextWeek(client *httpclient.Client, collector *notify.Collector) int {
	var targetRound int // 0 until the round is known

	spent, err := func() (int, error) {
		if err := bootstrapElSession(client); err != nil {
			return 0, err
		}

		ri, err := fetchRoundRemainTime(client)
		if err != nil {
			return 0, err
		}
		targetRound = ri.nextRound

		deposit, ok, err := verifyDeposit(client, targetRound, collector)
		if err != nil || !ok {
			return 0, err
		}

		ok, err = checkForDuplicates(client, ri, deposit, collector)
		if err != nil || !ok {
			return 0, err
		}

		return submitReservation(client, ri, deposit, collector)
	}()

	if err != nil {
		code := dherr.Code(err)
		if code == "" {
			code = "PENSION_UNEXPECTED_ERROR"
		}
		details := []notify.KV{{Key: detailErrCode, Value: code}}
		if targetRound > 0 {
			details = append(details, notify.KV{Key: detailTargetRound, Value: fmt.Sprintf("%d회", targetRound)})
		}
		collector.Add(notify.Payload{
			Type:    notify.Error,
			Title:   titlePensionFail,
			Message: "연금복권 예약 중 오류가 발생했습니다: " + err.Error(),
			Details: details,
		})
	}
	return spent
}
