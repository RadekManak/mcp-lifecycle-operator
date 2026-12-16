package runner

import (
	"fmt"
	"os"
	"slices"
	"strings"
)

const upgradePhaseEnv = "MCPLO_UPGRADE_PHASE"

func (r *Runner) dedicatedUpgradeArgs(phase string, args []string) ([]string, error) {
	var required []string
	var selector string
	switch phase {
	case "pre":
		required = []string{"-profile=pre-upgrade"}
		selector = "-test.run=^TestPreUpgrade$"
	case "post":
		required = []string{"-profile=post-upgrade"}
		selector = "-test.run=^TestPostUpgrade$"
	case "observe":
		if strings.TrimSpace(os.Getenv("MCPLO_OBSERVER_ID")) == "" {
			return nil, fmt.Errorf("MCPLO_UPGRADE_PHASE=observe requires MCPLO_OBSERVER_ID")
		}
		selector = "-test.run=^TestUpgradeAvailabilityObserver$"
	default:
		return nil, fmt.Errorf("unknown MCPLO_UPGRADE_PHASE %q", phase)
	}

	// The executor receives the canonical selector added by the parent.
	selected := slices.Concat(required, []string{selector})
	if !slices.Equal(args, required) && !slices.Equal(args, selected) {
		return nil, fmt.Errorf("MCPLO_UPGRADE_PHASE=%s accepts only %q or %q", phase, required, selected)
	}
	for _, key := range []string{"UPGRADE_TEST_RUN_ID", "MCPLO_SOURCE_VERSION", "MCPLO_TARGET_VERSION"} {
		if strings.TrimSpace(os.Getenv(key)) == "" {
			return nil, fmt.Errorf("MCPLO_UPGRADE_PHASE=%s requires %s", phase, key)
		}
	}
	if r.TestCount != "1" {
		return nil, fmt.Errorf("packaged upgrade hooks require E2E_COUNT=1")
	}
	if !r.explicitTestTimeout || r.TestTimeout <= 0 {
		return nil, fmt.Errorf("packaged upgrade hooks require an explicit positive E2E_PACKAGE_TIMEOUT")
	}
	return selected, nil
}
