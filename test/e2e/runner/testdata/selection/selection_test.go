package selection

import (
	"context"
	"os"
	"testing"

	"sigs.k8s.io/e2e-framework/pkg/env"
	"sigs.k8s.io/e2e-framework/pkg/envconf"
	"sigs.k8s.io/e2e-framework/pkg/features"
)

func TestSelection(t *testing.T) {
	cfg := envconf.New().
		WithLabels(map[string][]string{"speed": {"fast"}}).
		WithSkipLabels(map[string][]string{"excluded": {"true"}})
	testenv := env.NewWithConfig(cfg)
	testenv.Test(t,
		features.New(`unmatched "quoted"`).WithLabel("speed", "slow").
			Assess("must not run", unexpectedAssessment).Feature(),
		features.New("excluded").WithLabel("speed", "fast").WithLabel("excluded", "true").
			Assess("must not run", unexpectedAssessment).Feature(),
		features.New("selected").WithLabel("speed", "fast").
			Assess("runtime skip", func(ctx context.Context, t *testing.T, _ *envconf.Config) context.Context {
				t.Skip("network unavailable")
				return ctx
			}).
			Assess("result", func(ctx context.Context, t *testing.T, _ *envconf.Config) context.Context {
				if os.Getenv("SELECTION_FIXTURE_FAIL") == "true" {
					t.Error("selected assessment failed")
				}
				return ctx
			}).Feature(),
	)
}

func TestRuntimeSkippedParent(t *testing.T) {
	testenv := env.NewWithConfig(envconf.New().WithLabels(map[string][]string{"speed": {"fast"}}))
	testenv.Test(t, features.New("excluded child").WithLabel("speed", "slow").Feature())
	t.Skip("parent runtime prerequisite unavailable")
}

func unexpectedAssessment(ctx context.Context, t *testing.T, _ *envconf.Config) context.Context {
	t.Fatal("excluded assessment ran")
	return ctx
}
