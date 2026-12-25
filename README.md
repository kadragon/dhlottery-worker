# DHLottery Worker

DHLottery(동행복권) 자동 구매와 알림을 위한 GitHub Actions 기반 서비스입니다.

## 주요 기능

- 🎰 자동 로또 구매 (주 5게임)
- 🎫 연금복권720+ 다음 주 예약 구매
- 💰 잔액 모니터링
- 🏆 지난주 당첨 확인과 누적 구매·당첨 결산
- 📱 Telegram 통합 알림 (1회 실행당 단일 메시지)
- ⏰ 스케줄 실행 (매주 월요일 10:00 KST)

## 구성

- `AGENTS.md`: 운영 규칙과 개발 원칙
- `cmd/worker/`: 실행 진입점
- `internal/`: 도메인/유틸 패키지
- `.github/workflows/lottery.yml`: GitHub Actions 워크플로

## 시작하기 (Fork & 설정)

### 사전 준비

- GitHub 계정
- [DHLottery(동행복권)](https://www.dhlottery.co.kr) 계정 (예치금 충전 필요)
- Telegram 봇 토큰 및 채팅 ID

### 1. 저장소 Fork

1. 이 저장소 우측 상단의 **Fork** 버튼을 클릭합니다.
2. Fork된 저장소로 이동합니다.

### 2. GitHub Actions 활성화

Fork된 저장소는 기본적으로 Actions가 비활성화되어 있습니다.

1. Fork된 저장소의 **Actions** 탭으로 이동합니다.
2. "I understand my workflows, go ahead and enable them" 버튼을 클릭합니다.

### 3. GitHub Secrets 설정

저장소 **Settings** → **Secrets and variables** → **Actions** → **New repository secret**에서 아래 4개 항목을 추가합니다:

| Secret 이름 | 설명 | 예시 |
|---|---|---|
| `USER_ID` | DHLottery 로그인 ID | `hong123` |
| `PASSWORD` | DHLottery 로그인 비밀번호 | `mypassword` |
| `TELEGRAM_BOT_TOKEN` | Telegram 봇 토큰 | `123456:ABC-DEF...` |
| `TELEGRAM_CHAT_ID` | 알림 받을 Telegram 채팅 ID | `987654321` |

> **Telegram 봇 생성 방법**: [@BotFather](https://t.me/BotFather)에게 `/newbot` 명령 → 봇 토큰 발급 → 봇과 대화 시작 후 [@userinfobot](https://t.me/userinfobot)에서 채팅 ID 확인

### 4. 동작 확인

1. **Actions** 탭 → **Lottery Automation** 워크플로 선택
2. **Run workflow** 버튼으로 수동 실행
3. 실행 로그와 Telegram 알림을 확인합니다.

설정 완료 후 매주 월요일 10:00 KST에 자동 실행됩니다.

### 로컬 개발 (선택)

로컬에서 실행하려면 Go 1.26+ 가 필요합니다.

```bash
git clone <your-fork-url>
cd dhlottery-worker
```

환경 변수를 설정합니다 (별도 `.env` 로더는 없습니다):

```bash
export USER_ID=hong123
export PASSWORD=mypassword
export TELEGRAM_BOT_TOKEN=123456:ABC-DEF...
export TELEGRAM_CHAT_ID=987654321

go run ./cmd/worker
```

## 개발

로컬 실행 (환경 변수 필요):
```bash
go run ./cmd/worker
```

테스트 실행:
```bash
go test ./...
```

커버리지 실행:
```bash
go test ./... -coverprofile=coverage.out
go tool cover -func=coverage.out
```

정적 분석 / 포맷:
```bash
go vet ./...
gofmt -l ./cmd ./internal
```

## 배포

GitHub Actions로 자동 실행됩니다.

- **스케줄**: 매주 월요일 10:00 KST (01:00 UTC)
- **워크플로**: `.github/workflows/lottery.yml`
- **수동 실행**: GitHub Actions 탭에서 “Run workflow” 사용

## 실행 흐름

1. **세션 초기화** → GET `/login` (DHJSESSIONID 쿠키 발급)
2. **RSA 키 조회** → GET `/login/selectRsaModulus.do`
3. **인증** → POST `/login/securityLoginCheck.do` (RSA 암호화 로그인)
4. **계정 조회** → 회차 `/lt645/selectThsLt645Info.do`, 잔액 `/mypage/selectUserMndp.do`
5. **잔액 확인** → 최소 잔액(10,000원)보다 적으면 충전 페이지만 열고 입금을 요청하며, 6~7단계는 건너뜀
6. **연금복권 예약** → 다음 주 연금복권720+ 자동 예약 구매
7. **로또 구매** → `/olotto/game/egovUserReadySocket.json` → `/olotto/game/execBuy.do`
8. **당첨 확인** → `/mypage/selectMyLotteryledger.do` (로또·연금복권 구매 내역)
9. **주간 결산** → 같은 구매 내역으로 누적 구매·당첨 금액 계산
10. **통합 알림** → 모든 결과를 단일 Telegram 메시지로 전송

로그인에 실패하면 4~9단계를 건너뛰고 오류만 알립니다.

## 비즈니스 규칙

- **최소 잔액**: 10,000원 (로또 5게임 5,000원 + 연금복권 예약 5,000원)
- **로또 구매 방식**: 자동 번호 생성 (genType "0")
- **연금복권720+**: 다음 주 회차 자동 예약, 이미 예약한 회차는 건너뜀
- **당첨 확인 범위**: 이전 주(월~일, KST)에 추첨한 로또와 연금복권, 등수와 관계없이 당첨금을 모두 합산
- **알림 방식**: 1회 실행당 모든 결과를 단일 Telegram 메시지로 통합 전송
- **실행 시간**: 매주 월요일 10:00 KST

## 보안

- 모든 인증 정보는 GitHub Secrets로 관리
- 로그/코드에 민감 정보 저장 금지
- 쿠키는 메모리에만 보관하고 디스크에는 아무것도 저장하지 않음
- 선택 사항인 비밀 gist(`GIST_TOKEN`, `GIST_ID`)를 설정하면 누적 결산 체크포인트와 전송에 실패한 알림만 그곳에 저장 ([설정 방법](docs/runbook.md))
- 개인 용도 전제

## 테스트

이 프로젝트는 **TDD(Test-Driven Development)**를 따릅니다.

1. 테스트부터 작성 (RED)
2. 최소 구현으로 통과 (GREEN)
3. 구조 개선 (REFACTOR)

### 테스트 커버리지

- 커버리지 게이트: 전체 statement **85%** 이상 (CI에서 강제)
- DHLottery JSON API 응답 형식의 픽스처 (`internal/dhlottery/testdata/`)
- 주입형 `Doer`(`internal/testutil`)로 실제 `httpclient.Client`를 구동하는 결정적 통합 테스트

## 유지보수

### 기능 추가 절차

1. `task-queue` 라벨이 붙은 GitHub 이슈에 항목을 추가하고 완료 조건(Sprint Contract) 정리
2. 테스트 작성 후 구현 (RED → GREEN → REFACTOR)
3. 변경 사항을 `AGENTS.md` 규칙에 맞게 정리

### 디버깅

GitHub Actions 로그 확인:
- Actions 탭 → 최신 워크플로 → “Run lottery workflow” 단계

로컬 테스트 상세 로그:
```bash
go test ./... -v
```

디버그 모드:
```bash
DEBUG=true go run ./cmd/worker
```

## 구현 메모

### 인증 흐름 (2026-01 기준)
- 세션 초기화 후 RSA 키 조회 및 암호화 로그인 수행
- 응답이 `loginSuccess.do`로 이동하거나, `userId` 쿠키가 있거나, 본문에 `isLoggedIn = true`가 있으면 성공으로 판단
- 비밀번호 변경 안내(`ExpryPswdNoti`)로 이동하면 변경을 미루고 로그인을 마침
- 리다이렉트는 수동 처리

### 계정 정보
- 잔액: `/mypage/selectUserMndp.do` JSON API (`crntEntrsAmt`)
- 회차: `/lt645/selectThsLt645Info.do` JSON API (`ltEpsd`)

### 로또 구매 프로토콜
- 2단계 원자적 구매 (ready → exec)
- 필요 헤더 및 날짜 파라미터 포함
- 성공 시 잔액 정보 포함 알림
- 실패 시 전체 흐름 중단 없이 알림 처리

### 연금복권720+ 예약
- 다음 주 회차 자동 예약 구매
- 예약 직전에 EL 사이트의 `/checkDeposit.do`로 예치금을 다시 확인
- 예치금이 부족하면 경고를 알리고 건너뜀

### 당첨 확인
- 구매 내역: `/mypage/selectMyLotteryledger.do` JSON API (당첨금 `ltWnAmt`, 추첨일 `epsdRflDt`)
- 이전 주에 추첨한 모든 등수의 당첨금을 합산해 주간 결산의 `지난주 당첨`에 표시
- 미리 예약한 연금복권도 포함하도록 이전 주보다 35일 앞선 주문부터 조회
- 조회나 파싱에 실패하면 0원이 아니라 `조회 실패`로 표시

### 알림 통합
- 각 모듈은 알림을 직접 보내지 않고 `notify.Collector`에 모음
- 실행 종료 시 단일 Telegram 메시지로 통합 전송 (`---` 구분자)
- 재시도 후에도 전송하지 못하면 종료 코드 2로 끝나고, gist를 설정했으면 메시지를 그곳에 저장

## 참고

- [roeniss/dhlottery-api](https://github.com/roeniss/dhlottery-api)

## 면책

개인 자동화 도구이며 상업적 사용을 금지합니다.
