// Command worker is the GitHub Actions entry point: it validates the
// environment and runs the lottery workflow once.
package main

import (
	"os"
	"time"

	"github.com/kadragon/dhlottery-worker/internal/dhlottery"
	"github.com/kadragon/dhlottery-worker/internal/env"
	"github.com/kadragon/dhlottery-worker/internal/logger"
	"github.com/kadragon/dhlottery-worker/internal/workflow"
)

// Indirected for tests.
var (
	validateEnv = env.Validate
	runWorkflow = func(now time.Time) workflow.Result {
		return workflow.RunWorkflow(now, dhlottery.NewClient())
	}
	nowFn = time.Now
)

// run executes the workflow and returns the process exit code:
//
//	0 success, 1 validation or workflow error, 2 unconfirmed delivery.
func run() int {
	if err := validateEnv(); err != nil {
		logger.Error("Lottery workflow failed", logger.Fields{"error": err.Error()})
		return 1
	}

	logger.Info("Starting lottery workflow", nil)

	result := runWorkflow(nowFn())
	if result.Failed {
		logger.Error("Lottery workflow reported an error; verify order history before rerunning", nil)
	}
	if !result.Notified {
		logger.Error("Lottery workflow completed but Telegram notification failed", nil)
		return 2
	}
	if result.Failed {
		return 1
	}
	logger.Info("Lottery workflow completed successfully", nil)
	return 0
}

func main() {
	os.Exit(run())
}
