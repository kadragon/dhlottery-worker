# DHLottery Worker

GitHub Actions에서 매주 동행복권에 로그인해 복권을 구매하고 결과를 Telegram으로 보냅니다.

## 주요 기능

- 매주 월요일 오전 10시(한국 시간)에 로또 5게임 자동 구매
- 다음 주 연금복권720+ 예약 구매
- 예치금 잔액 확인과 입금 안내
- 지난주 당첨 확인과 누적 구매액·당첨금 결산
- 실행 결과를 Telegram 메시지 한 건으로 전송

## 구성

- `AGENTS.md`에 운영 규칙과 개발 원칙을 정리했습니다.
- `cmd/worker/`에서 프로그램을 시작합니다.
- `internal/`에 구매, 결산, 알림 등 기능별 패키지가 있습니다.
- [자동 실행 워크플로](.github/workflows/lottery.yml)에서 실행 일정과 환경 변수를 지정합니다.

## 시작하기

### 사전 준비

- GitHub 계정
- 예치금을 충전한 [동행복권](https://www.dhlottery.co.kr) 계정
- Telegram 봇 토큰과 알림을 받을 채팅 ID

[@BotFather](https://t.me/BotFather)에게 `/newbot`을 보내 봇을 만들고 토큰을 발급받습니다.
새 봇과 대화를 시작합니다. 개인 채팅 ID는 [@userinfobot](https://t.me/userinfobot)에서 확인할 수 있습니다.

### 1. 저장소 포크하기

저장소 오른쪽 위에서 **Fork**를 눌러 내 계정에 복사한 뒤 새 저장소로 이동하세요.

### 2. GitHub Actions 활성화

포크한 저장소의 **Actions** 탭에서 워크플로가 꺼져 있으면 **I understand my workflows, go ahead and enable them**을 누릅니다.
**Lottery Automation**에 **Enable workflow**가 표시되면 눌러 예약 실행을 켭니다.

### 3. GitHub Secrets 설정

저장소의 **Settings** → **Secrets and variables** → **Actions**에서 **New repository secret**을 눌러 다음 네 값을 각각 등록하세요.

| 필수 항목 | 설명 |
|---|---|
| `USER_ID` | 동행복권 로그인 ID |
| `PASSWORD` | 동행복권 비밀번호 |
| `TELEGRAM_BOT_TOKEN` | Telegram 봇 토큰 |
| `TELEGRAM_CHAT_ID` | 알림을 받을 Telegram 채팅 ID |

다음 설정은 선택 사항입니다.

| 저장 위치 | 이름 | 용도 |
|---|---|---|
| **Variables** | `LEDGER_START_DATE` | 누적 결산 시작일을 `YYYYMMDD` 형식으로 지정합니다. 기본값은 `20200101`입니다. |
| **Secrets** | `GIST_TOKEN`, `GIST_ID` | `gist` 권한이 있는 토큰과 비밀 Gist ID를 함께 등록하면 누적 결산 중간 결과와 마지막 미전송 알림을 저장합니다. [설정 방법](docs/runbook.md#ledger-checkpoint-setup-one-time-optional) |

### 4. 동작 확인

> **수동 실행과 로컬 실행도 실제로 복권을 구매합니다.** 구매 내역 반영이 늦어질 수 있습니다. 결과가 불확실하면 재실행하지 말고 동행복권에서 구매·예약 내역을 확인하세요.

1. **Actions** 탭에서 **Lottery Automation**을 선택하세요.
2. **Run workflow**를 눌러 실행합니다.
3. 실행 로그와 Telegram 알림에서 구매 결과를 확인하세요.

### 로컬 실행

Go 1.26.0 이상이 필요합니다. 아래 주소를 포크한 저장소의 URL로 바꿉니다.

```bash
git clone <your-fork-url>
cd dhlottery-worker
```

셸에서 위의 필수 환경 변수 네 개를 설정한 뒤 실행하세요. 프로그램은 `.env` 파일을 자동으로 읽지 않습니다.

```bash
go run ./cmd/worker
```

## 개발

전체 테스트를 실행하고 코드 커버리지를 확인합니다.

```bash
go test ./...
go test ./... -coverprofile=coverage.out
go tool cover -func=coverage.out
```

정적 분석을 실행하고 서식을 고칠 파일을 찾습니다.

```bash
go vet ./...
gofmt -l ./cmd ./internal
```

## 배포

별도 서버 없이 GitHub Actions에서 [lottery.yml](.github/workflows/lottery.yml)을 실행합니다.
예약 시각은 매주 월요일 01:00 UTC(한국 시간 오전 10시)입니다. 수동 실행 방법은 [동작 확인](#4-동작-확인)을 참고하세요.

## 실행 흐름

1. `GET /login`으로 세션 쿠키 `DHJSESSIONID`를 받습니다.
2. `GET /login/selectRsaModulus.do`로 RSA 키를 조회합니다.
3. 로그인 정보를 암호화해 `POST /login/securityLoginCheck.do`로 보냅니다.
4. 로또 회차와 예치금 잔액을 확인합니다.
5. 잔액이 10,000원 미만이면 50,000원 충전 페이지 접속을 시도하고 입금을 안내합니다. 자동으로 입금하지 않습니다.
6. 다음 주 연금복권720+를 예약해 둡니다.
7. 최근 구매 내역을 확인하고 같은 회차의 로또 구매 이력이 없을 때만 5게임을 구매합니다.
8. 구매 내역에서 지난주 추첨 결과를 찾습니다.
9. 이번 주 구매액, 지난주 당첨금, 누적 구매액과 당첨금, 누적 손익을 계산합니다.
10. 결과를 모아 Telegram으로 보냅니다.

로그인에 실패하면 4~9단계를 건너뛰고 오류를 알립니다. 로그인이나 구매·예약 오류가 발생하면 알림이 전달돼도 실행은 실패로 표시됩니다.
잔액이 부족하거나 계정 조회에 실패하면 6~7단계만 건너뛰고 당첨 확인과 결산은 계속합니다.

## 구매 및 결산 기준

- 연금복권 예약 5,000원과 로또 5게임 5,000원을 합쳐 예치금이 최소 10,000원이어야 구매를 시작합니다.
- 이미 예약한 연금복권 회차는 건너뜁니다. 로또 번호는 자동으로 선택합니다(`genType` 값 `"0"`).
- 한국 시간으로 지난 월요일부터 일요일까지 추첨한 로또와 연금복권의 당첨금을 등수와 관계없이 합산합니다.
- `이번 주 구매`는 이번 실행에서 구매·예약에 성공한 금액입니다. `결산`은 누적 당첨금에서 누적 구매액을 뺀 금액입니다.

## 보안

- 인증 정보는 GitHub Secrets로 관리하고 코드나 로그에 남기지 마세요.
- 세션 쿠키는 메모리에만 보관합니다.
- 비밀 Gist를 사용하면 `ledger-checkpoint.json`에 결산 중간 결과를, `undelivered-notification.md`에 마지막 전송 실패 메시지를 저장합니다. 이후 전송에 성공해도 이전 실패 메시지는 남습니다.

## 테스트

기능을 추가할 때는 테스트 주도 개발(TDD) 순서를 따릅니다. 먼저 실패하는 테스트를 작성하고 테스트를 통과할 만큼만 구현한 뒤 코드 구조를 다듬습니다.

### 테스트 커버리지

CI를 통과하려면 전체 구문 커버리지가 **85% 이상**이어야 합니다.
통합 테스트는 `internal/dhlottery/testdata/`의 동행복권 JSON 응답 예시와 `internal/testutil`의 테스트용 `Doer`를 사용해 실제 `httpclient.Client`의 동작을 검증할 수 있습니다.

## 유지보수

### 기능 추가 절차

1. GitHub 이슈에 `task-queue` 라벨을 붙이고 완료 조건을 이슈나 작업 기간에만 쓰는 `tasks.md`에 기록합니다.
2. 테스트를 먼저 작성하고 구현한 뒤 구조를 다듬습니다.
3. `AGENTS.md`에 따라 변경 사항을 검증합니다.

### 디버깅

**Actions** 탭에서 **Lottery Automation**의 최근 실행을 열고 **Run lottery workflow** 단계의 로그를 확인하세요.

로컬에서 테스트 로그를 자세히 보려면 다음 명령을 실행하세요.

```bash
go test ./... -v
```

실제 구매 과정의 디버그 로그를 보려면 다음 명령을 실행하세요.

```bash
DEBUG=true go run ./cmd/worker
```

## 구현 메모

### 인증 흐름

로그인 리디렉션은 코드에서 직접 처리합니다. `loginSuccess.do`로 이동하거나 `userId` 쿠키가 있거나 응답 본문에 `isLoggedIn = true`가 있으면 로그인 성공으로 판단합니다.
비밀번호 변경 안내(`ExpryPswdNoti`)가 나오면 “다음에 변경”을 선택하고 `userId` 쿠키를 확인합니다.

### 계정 정보

| 조회 항목 | API 경로 | 응답 필드 |
|---|---|---|
| 잔액 | `/mypage/selectUserMndp.do` | `crntEntrsAmt` |
| 로또 회차 | `/lt645/selectThsLt645Info.do` | `ltEpsd` |

### 로또 구매 절차

`/olotto/game/egovUserReadySocket.json`에서 구매 준비 정보를 받은 뒤 필요한 헤더와 날짜를 포함해 `/olotto/game/execBuy.do`로 구매 요청을 보냅니다.
성공하면 구매 전 잔액에서 구매액을 뺀 금액을 알립니다. 실패하면 오류를 알림에 넣고 다음 단계로 넘어갑니다.

### 연금복권720+ 예약

예약 직전에 연금복권 사이트의 `/checkDeposit.do`로 예치금을 다시 확인합니다. 예치금이 부족하면 경고를 남기고 예약을 건너뜁니다.

### 당첨 확인

`/mypage/selectMyLotteryledger.do`에서 구매 내역을 조회합니다. 미리 예약한 연금복권도 포함하려고 지난주 월요일보다 35일 앞선 주문부터 살펴봅니다.
추첨일(`epsdRflDt`)을 기준으로 지난주 당첨금(`ltWnAmt`)을 합산합니다.

구매 내역을 읽지 못하거나 당첨 내역의 추첨일을 확인할 수 없으면 `지난주 당첨`에는 `조회 실패`가 표시됩니다. 누적 결산은 추첨일과 별개로 계산합니다.

### 누적 결산

비밀 Gist를 설정하면 실행일 기준 35일 전까지의 누적 금액을 체크포인트로 저장하고 다음 실행에서 그 이후 주문부터 읽습니다.
Gist를 설정하지 않았거나 체크포인트가 유효하지 않으면 결산 시작일부터 다시 읽습니다. 매월 1~7일에는 전체 조회를 먼저 시도합니다.

### 알림 통합

각 모듈은 `notify.Collector`에 결과를 추가합니다. 실행을 마치면 각 항목을 `---`로 구분해 Telegram 메시지 한 건으로 보냅니다.
Telegram이 HTTP 2xx로 응답해도 본문에서 `ok: true`를 확인할 수 없으면 중복 전송을 막기 위해 다시 보내지 않습니다.
전송을 확인하지 못하면 비밀 Gist가 설정된 경우 메시지 저장을 시도하고 종료 코드 2로 끝납니다.
이때 복권 구매는 이미 끝났을 수 있습니다. 다시 실행하기 전에 구매 내역과 Telegram 대화를 확인하세요.

## 참고

- [roeniss/dhlottery-api](https://github.com/roeniss/dhlottery-api)

## 면책

개인용 자동화 도구입니다. 상업적 사용을 금지합니다.
