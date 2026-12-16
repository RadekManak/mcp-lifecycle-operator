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
	"flag"
	"fmt"
	"os"
	"strconv"
	"time"

	"sigs.k8s.io/e2e-framework/pkg/envconf"
)

func validateTestRun(mode, canonical string, provided map[string]bool) error {
	if provided["test.run"] && flag.Lookup("test.run").Value.String() != canonical {
		return fmt.Errorf("live %s mode accepts only -test.run=%s", mode, canonical)
	}
	return nil
}

func validateLiveTimeout(mode string, provided, hasFlag bool, value string) error {
	if mode != ModeUpgrade && !provided {
		return nil
	}
	if !hasFlag {
		return fmt.Errorf("live %s mode requires a positive -test.timeout", mode)
	}
	timeout, err := time.ParseDuration(value)
	if err != nil || timeout <= 0 {
		return fmt.Errorf("live %s mode requires a positive -test.timeout", mode)
	}
	return nil
}

func validateLiveInvocation(mode string, cfg *envconf.Config) error {
	canonical := map[string]string{
		ModeUpgrade: "^TestUpgrade$", ModePreUpgrade: "^TestPreUpgrade$", ModePostUpgrade: "^TestPostUpgrade$",
	}[mode]
	if got := cfg.Labels()[ModeLabel]; len(got) != 1 || got[0] != mode {
		return fmt.Errorf("live %s mode requires matching mode labels", mode)
	}
	return validateUpgradeFlags(mode, canonical, cfg, os.Getenv(rhoaiPhaseEnv) != "")
}

// validateObserverFlags applies the shared execution guards to the observer.
// The observer owns its environment, identity and profile checks.
func validateObserverFlags(cfg *envconf.Config) error {
	if len(cfg.Labels()) != 0 {
		return fmt.Errorf("availability observer rejects label filters")
	}
	return validateUpgradeFlags("observe", "^TestUpgradeAvailabilityObserver$", cfg, true)
}

func validateUpgradeFlags(mode, canonical string, cfg *envconf.Config, dedicated bool) error {
	provided := map[string]bool{}
	flag.Visit(func(f *flag.Flag) { provided[f.Name] = true })
	if dedicated && (!provided["test.run"] || !provided["test.timeout"]) {
		return fmt.Errorf("live %s mode requires -test.run=%s and a positive -test.timeout", mode, canonical)
	}
	if err := validateTestRun(mode, canonical, provided); err != nil {
		return err
	}
	for _, name := range []string{"test.skip", "test.list", "test.bench", "test.fuzz"} {
		if provided[name] {
			return fmt.Errorf("live %s mode does not support -%s", mode, name)
		}
	}
	for _, name := range []string{"test.short", "test.failfast"} {
		if provided[name] && flag.Lookup(name).Value.String() == "true" {
			return fmt.Errorf("live %s mode does not support -%s", mode, name)
		}
	}
	if provided["test.count"] {
		value, err := strconv.Atoi(flag.Lookup("test.count").Value.String())
		if err != nil {
			return fmt.Errorf("invalid -test.count: %w", err)
		}
		if value != 1 {
			return fmt.Errorf("live %s mode requires exactly one execution (-test.count=1)", mode)
		}
	}
	if mode == ModeUpgrade {
		parallel := flag.Lookup("test.parallel")
		if parallel == nil {
			return fmt.Errorf("live %s mode requires at least two parallel slots", mode)
		}
		value, err := strconv.Atoi(parallel.Value.String())
		if err != nil || value < 2 {
			return fmt.Errorf("live %s mode needs at least two parallel slots", mode)
		}
	}
	if count := os.Getenv("E2E_COUNT"); count != "" && count != "1" {
		return fmt.Errorf("live %s mode requires E2E_COUNT=1", mode)
	}
	timeoutFlag := flag.Lookup("test.timeout")
	hasTimeout := timeoutFlag != nil
	timeoutValue := ""
	if hasTimeout {
		timeoutValue = timeoutFlag.Value.String()
	}
	if err := validateLiveTimeout(mode, provided["test.timeout"], hasTimeout, timeoutValue); err != nil {
		return err
	}
	if cfg.DryRunMode() || cfg.FailFast() {
		return fmt.Errorf("live %s mode does not support framework dry-run or fail-fast mode", mode)
	}
	if cfg.FeatureRegex() != nil || cfg.AssessmentRegex() != nil || cfg.SkipFeatureRegex() != nil || cfg.SkipAssessmentRegex() != nil ||
		len(cfg.SkipLabels()) != 0 {
		return fmt.Errorf("live %s mode rejects feature, assessment, skip, and conflicting label filters", mode)
	}
	if provided["test.cpu"] {
		return fmt.Errorf("live %s mode does not support -test.cpu repetitions", mode)
	}
	return nil
}
