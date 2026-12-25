package dhlottery

import (
	"fmt"

	"github.com/kadragon/dhlottery-worker/internal/constants"
	"github.com/kadragon/dhlottery-worker/internal/dherr"
	"github.com/kadragon/dhlottery-worker/internal/httpclient"
	"github.com/kadragon/dhlottery-worker/internal/logger"
)

// 2026-01: the homepage is JS-rendered, so account info is read from JSON APIs:
//   - /lt645/selectThsLt645Info.do  -> current lotto round (public)
//   - /mypage/selectUserMndp.do     -> available balance (authenticated)
const (
	lottoRoundAPIURL = "https://www.dhlottery.co.kr/lt645/selectThsLt645Info.do"
	balanceAPIURL    = "https://www.dhlottery.co.kr/mypage/selectUserMndp.do"
	accountModule    = "account"
)

// getAccountInfo fetches the current round and available balance.
func getAccountInfo(client *httpclient.Client) (AccountInfo, error) {
	logger.Debug("Fetching lotto round API", logger.Fields{logger.FieldModule: accountModule, "url": lottoRoundAPIURL})

	roundResp, err := fetchAccountAPI(client, "round", lottoRoundAPIURL, nil)
	if err != nil {
		return AccountInfo{}, err
	}
	currentRound, err := parseRoundFromAPI(roundResp)
	if err != nil {
		return AccountInfo{}, err
	}

	logger.Debug("Fetching balance API", logger.Fields{logger.FieldModule: accountModule, "url": balanceAPIURL})

	balanceResp, err := fetchAccountAPI(client, "balance", balanceAPIURL, map[string]string{
		constants.HeaderReferer: "https://www.dhlottery.co.kr/mypage/home",
	})
	if err != nil {
		return AccountInfo{}, err
	}
	balance, err := parseBalanceFromAPI(balanceResp)
	if err != nil {
		return AccountInfo{}, err
	}

	return AccountInfo{Balance: balance, CurrentRound: currentRound}, nil
}

// fetchAccountAPI returns the 200 answer of the named API. The error of any other
// status names the redirect target, if there is one.
func fetchAccountAPI(client *httpclient.Client, name, apiURL string, headers map[string]string) (*httpclient.Response, error) {
	resp, err := client.Fetch(apiURL, httpclient.RequestOptions{Headers: headers})
	if err != nil {
		return nil, err
	}
	if resp.Status != 200 {
		msg := fmt.Sprintf("Account fetch failed at %s API (url: %s): HTTP %d", name, apiURL, resp.Status)
		if location := resp.Header.Get("Location"); location != "" {
			msg += " (Location: " + location + ")"
		}
		return nil, dherr.New(msg, "ACCOUNT_FETCH_FAILED")
	}
	return resp, nil
}

func parseRoundFromAPI(resp *httpclient.Response) (int, error) {
	var data struct {
		Data struct {
			Result struct {
				LtEpsd   int    `json:"ltEpsd"`
				LtRflYmd string `json:"ltRflYmd"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := resp.JSON(&data); err != nil {
		return 0, dherr.New("Failed to parse lottery round from API: "+err.Error(), "ACCOUNT_PARSE_ROUND_FAILED")
	}
	round := data.Data.Result.LtEpsd
	if round <= 0 {
		return 0, dherr.New("Failed to parse lottery round from API: missing or invalid ltEpsd", "ACCOUNT_PARSE_ROUND_FAILED")
	}
	logger.Debug("Found current round from API", logger.Fields{
		logger.FieldModule: accountModule, "round": round, "drawDate": data.Data.Result.LtRflYmd,
	})
	return round, nil
}

func parseBalanceFromAPI(resp *httpclient.Response) (int, error) {
	var data struct {
		Data struct {
			UserMndp struct {
				CrntEntrsAmt *int `json:"crntEntrsAmt"`
			} `json:"userMndp"`
		} `json:"data"`
	}
	if err := resp.JSON(&data); err != nil {
		return 0, dherr.New("Failed to parse balance from API: "+err.Error(), "ACCOUNT_PARSE_BALANCE_FAILED")
	}
	if data.Data.UserMndp.CrntEntrsAmt == nil {
		return 0, dherr.New("Failed to parse balance from API: Missing crntEntrsAmt in API response", "ACCOUNT_PARSE_BALANCE_FAILED")
	}
	balance := *data.Data.UserMndp.CrntEntrsAmt
	logger.Debug("Found balance from API", logger.Fields{logger.FieldModule: accountModule, "balance": balance})
	if balance < 0 {
		return 0, dherr.New(fmt.Sprintf("Invalid balance: %d (must be >= 0)", balance), "ACCOUNT_INVALID_DATA")
	}
	return balance, nil
}
