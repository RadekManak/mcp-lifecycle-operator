//go:build e2e

/*
Copyright 2026 The Kubernetes Authors

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
 distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package upgrade

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"syscall"
	"testing"
	"time"
)

func TestUpgradeAvailabilityObserver(t *testing.T) {
	if os.Getenv(rhoaiPhaseEnv) != "observe" {
		t.Skip("availability observer requires MCPLO_UPGRADE_PHASE=observe")
	}
	target, err := validateObserverInvocation(cfg)
	if err != nil {
		t.Fatal(err)
	}
	summary := availabilitySummary{
		RunID:      os.Getenv("UPGRADE_TEST_RUN_ID"),
		ObserverID: os.Getenv("MCPLO_OBSERVER_ID"),
		Interval:   stableSampleInterval.String(),
	}
	ctx, stop := signal.NotifyContext(t.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	deadline, hasDeadline := t.Deadline()
	ctx, cancel := context.WithDeadline(ctx, boundedHookDeadline(time.Now(), deadline.Add(-observerCleanupTimeout), hasDeadline, observerLifetime, false))
	defer cancel()
	err = runAvailabilityObserver(ctx, cfg, target, &summary, t.Logf)
	if summaryErr := summary.write(t.Logf); summaryErr != nil {
		err = errors.Join(err, summaryErr)
	}
	if err != nil {
		t.Fatal(err)
	}
}
