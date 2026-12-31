package dhlottery

import (
	"encoding/json"
	"errors"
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
	elSuccessCode     = "100"

	titlePensionFail  = "연금복권 예약 실패"
	titlePensionSkip  = "연금복권 예약 건너뜀"
	detailTargetRound = "대상회차"
)

type roundInfo struct {
	currentRound    int
	nextRound       int
	nextDrawDateDot string
}

// reserveStop ends the reserve for a reason the user should read as is, such as
// a refusal by the site or a round that is already reserved. Any other error is
// reported as an unexpected failure.
type reserveStop struct {
	payload notify.Payload
}

func (e *reserveStop) Error() string { return e.payload.Message }

// refused is the reserveStop for an EL answer whose resultCode is not success.
func refused(message string, result elResultBase, targetRound int) error {
	return &reserveStop{notify.Payload{
		Type:    notify.Error,
		Title:   titlePensionFail,
		Message: message + ": " + result.ResultMsg,
		Details: []notify.KV{
			{Key: detailErrCode, Value: result.ResultCode},
			{Key: detailTargetRound, Value: fmt.Sprintf("%d회", targetRound)},
		},
	}}
}

// elAjaxHeaders returns the headers of an EL API call made from the reserve page.
func elAjaxHeaders() map[string]string {
	return map[string]string{
		constants.HeaderContentType:    "application/x-www-form-urlencoded; charset=UTF-8",
		"Origin":                       elBaseURL,
		constants.HeaderReferer:        reservePageURL,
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
	totalResp, err := client.Fetch(totalGameURL, httpclient.RequestOptions{})
	if err != nil {
		return err
	}
	if totalResp.Status != 200 {
		return dherr.New(fmt.Sprintf("Failed to load EL total game page: HTTP %d", totalResp.Status), "PENSION_BOOTSTRAP_FAILED")
	}

	reserveResp, err := client.Fetch(reservePageURL, httpclient.RequestOptions{
		Headers: map[string]string{
			constants.HeaderReferer: totalGameURL,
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
		Headers: elAjaxHeaders(),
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
	if data.ResultCode != elSuccessCode {
		return roundInfo{}, dherr.New(fmt.Sprintf("Round remain time API failed: %s %s", data.ResultCode, data.ResultMsg), data.ResultCode)
	}

	currentRound, err := strconv.Atoi(data.Round)
	if err != nil || currentRound <= 0 {
		return roundInfo{}, dherr.New("Invalid round value: "+data.Round, "PENSION_INVALID_ROUND")
	}

	drawDate, err := datekst.ParseYmd(data.DrawDate)
	if err != nil {
		return roundInfo{}, dherr.New(fmt.Sprintf("Invalid draw date: %q", data.DrawDate), "PENSION_INVALID_DRAW_DATE")
	}
	return roundInfo{
		currentRound:    currentRound,
		nextRound:       currentRound + 1, // pension draws are weekly and sequential
		nextDrawDateDot: toDotDate(datekst.AddDaysToYmd(drawDate, 7)),
	}, nil
}

// postEncrypted posts plainForm as an encrypted EL call about targetRound and
// decodes the answer into out. An answer whose resultCode is not success is
// returned as a reserveStop that starts with refusal, so on a nil error out
// always holds a successful answer.
func postEncrypted(client *httpclient.Client, endpoint, plainForm string, targetRound int, refusal string, out elAnswer) (status int, err error) {
	sessionID, err := getSessionID(client)
	if err != nil {
		return 0, err
	}
	encryptedQ, err := EncryptElQ(plainForm, sessionID)
	if err != nil {
		return 0, err
	}

	resp, err := client.Fetch(endpoint, httpclient.RequestOptions{
		Method:  http.MethodPost,
		Headers: elAjaxHeaders(),
		Body:    url.Values{"q": {encryptedQ}}.Encode(),
	})
	if resp != nil {
		status = resp.Status
	}
	if err != nil {
		return status, err
	}
	if resp.Status != 200 {
		return status, dherr.New(fmt.Sprintf("EL API request failed: HTTP %d", resp.Status), "PENSION_API_FAILED")
	}

	var enc elEncryptedResponse
	if err := resp.JSON(&enc); err != nil {
		return status, err
	}
	if enc.Q == "" {
		return status, dherr.New("EL API response is missing q payload", "PENSION_API_INVALID_RESPONSE")
	}

	decrypted, err := DecryptElQ(enc.Q, sessionID)
	if err != nil {
		return status, err
	}
	if err := json.Unmarshal([]byte(decrypted), out); err != nil {
		return status, err
	}
	if result := out.result(); result.ResultCode != elSuccessCode {
		return status, refused(refusal, result, targetRound)
	}
	return status, nil
}

// verifyDeposit returns the deposit once it covers the reserve.
func verifyDeposit(client *httpclient.Client, targetRound int) (int, error) {
	var data elDepositResponse
	if _, err := postEncrypted(client, checkDepositURL, frmAutoSerialized, targetRound,
		"연금복권 예치금 조회에 실패했습니다", &data); err != nil {
		return 0, err
	}

	deposit, err := strconv.Atoi(data.Deposit)
	if err != nil {
		return 0, &reserveStop{notify.Payload{
			Type:    notify.Error,
			Title:   titlePensionFail,
			Message: "연금복권 예치금 값을 파싱하지 못했습니다.",
		}}
	}
	if deposit < constants.PensionReserveCost {
		return 0, &reserveStop{notify.Payload{
			Type:    notify.Warning,
			Title:   titlePensionSkip,
			Message: "연금복권 예약에 필요한 예치금이 부족하여 예약을 건너뜁니다.",
			Details: []notify.KV{
				{Key: detailTargetRound, Value: fmt.Sprintf("%d회", targetRound)},
				{Key: "필요금액", Value: format.Currency(constants.PensionReserveCost)},
				{Key: "보유예치금", Value: format.Currency(deposit)},
			},
		}}
	}
	return deposit, nil
}

// checkForDuplicates returns nil when the target round is still free to reserve.
func checkForDuplicates(client *httpclient.Client, ri roundInfo, deposit int) error {
	var data elCheckMyReserveResponse
	if _, err := postEncrypted(client, checkMyReserveURL, buildReserveFormPayload(ri, deposit, ""), ri.nextRound,
		"연금복권 중복 예약 확인에 실패했습니다", &data); err != nil {
		return err
	}

	// An explicit empty list clears the round. Missing or unreadable
	// entries cannot rule out an existing reservation.
	incomplete := data.DoubleRound == nil
	var duplicates []string
	for _, item := range data.DoubleRound {
		n, err := strconv.Atoi(item.DoubleRound)
		if err != nil || n <= 0 {
			incomplete = true
		} else if n == ri.nextRound {
			duplicates = append(duplicates, fmt.Sprintf("%s회 %s매", item.DoubleRound, item.DoubleCnt))
		}
	}
	if len(duplicates) > 0 {
		return &reserveStop{notify.Payload{
			Type:    notify.Warning,
			Title:   titlePensionSkip,
			Message: fmt.Sprintf("대상 회차(%d회)가 이미 예약되어 예약을 건너뜁니다.", ri.nextRound),
			Details: []notify.KV{{Key: "중복회차", Value: strings.Join(duplicates, ", ")}},
		}}
	}
	if incomplete {
		return &reserveStop{notify.Payload{
			Type:    notify.Error,
			Title:   titlePensionFail,
			Message: "연금복권 중복 예약 확인에 실패했습니다. 예약 내역을 확인해주세요.",
			Details: []notify.KV{{Key: detailTargetRound, Value: fmt.Sprintf("%d회", ri.nextRound)}},
		}}
	}
	return nil
}

// submitReservation places the reserve and returns its order number.
func submitReservation(client *httpclient.Client, ri roundInfo, deposit int) (orderNo string, err error) {
	var data elAddMyReserveResponse
	status, err := postEncrypted(client, addMyReserveURL, buildReserveFormPayload(ri, deposit, ri.nextDrawDateDot), ri.nextRound,
		"연금복권 예약 요청에 실패했습니다", &data)
	var refusal *reserveStop
	if errors.As(err, &refusal) && strings.TrimSpace(data.ResultCode) != "" {
		return "", err
	}
	if err != nil || strings.TrimSpace(data.ReserveOrderNo) == "" {
		unreadable := err != nil && refusal == nil && dherr.Code(err) != "PENSION_API_INVALID_RESPONSE"
		return "", &reserveStop{notify.Payload{
			Type:    notify.Error,
			Title:   "연금복권 예약 결과 확인 필요",
			Details: submissionDetails(status, unreadable),
			Message: fmt.Sprintf("%d회 연금복권 예약 결과가 불확실합니다. 재실행하지 말고 예약 내역을 확인해주세요.", ri.nextRound),
		}}
	}
	return data.ReserveOrderNo, nil
}

// reserveNextRound runs the reserve steps in order. A nil error means the
// reserve was placed. targetRound is 0 when err came before the round was known.
func reserveNextRound(client *httpclient.Client) (targetRound int, orderNo string, err error) {
	if err := bootstrapElSession(client); err != nil {
		return 0, "", err
	}
	ri, err := fetchRoundRemainTime(client)
	if err != nil {
		return 0, "", err
	}
	deposit, err := verifyDeposit(client, ri.nextRound)
	if err != nil {
		return ri.nextRound, "", err
	}
	if err := checkForDuplicates(client, ri, deposit); err != nil {
		return ri.nextRound, "", err
	}
	orderNo, err = submitReservation(client, ri, deposit)
	return ri.nextRound, orderNo, err
}

// reservePensionNextWeek reserves next week's pension 720+ ticket and returns
// only the KRW confirmed spent in this run. It never returns an error; every result is reported via exactly one
// notification.
func reservePensionNextWeek(client *httpclient.Client, collector *notify.Collector) int {
	targetRound, orderNo, err := reserveNextRound(client)
	if err != nil {
		collector.Add(reserveErrorPayload(err, targetRound))
		return 0
	}
	collector.Add(notify.Payload{
		Type:    notify.Success,
		Title:   "연금복권 예약 완료",
		Message: fmt.Sprintf("%d회 연금복권 예약을 완료했습니다.", targetRound),
		Details: []notify.KV{
			{Key: detailTargetRound, Value: fmt.Sprintf("%d회", targetRound)},
			{Key: "예약금액", Value: format.Currency(constants.PensionReserveCost)},
			{Key: "예약번호", Value: orderNo},
		},
	})
	return constants.PensionReserveCost
}

// reserveErrorPayload is the notification for a skipped, rejected or unconfirmed reserve.
func reserveErrorPayload(err error, targetRound int) notify.Payload {
	var stop *reserveStop
	if errors.As(err, &stop) {
		return stop.payload
	}
	code := dherr.Code(err)
	if code == "" {
		code = "PENSION_UNEXPECTED_ERROR"
	}
	details := []notify.KV{{Key: detailErrCode, Value: code}}
	if targetRound > 0 {
		details = append(details, notify.KV{Key: detailTargetRound, Value: fmt.Sprintf("%d회", targetRound)})
	}
	return notify.Payload{
		Type:    notify.Error,
		Title:   titlePensionFail,
		Message: "연금복권 예약 중 오류가 발생했습니다: " + err.Error(),
		Details: details,
	}
}
