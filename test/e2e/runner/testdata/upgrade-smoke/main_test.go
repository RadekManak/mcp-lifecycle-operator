package upgradesmoke

import (
	"context"
	"fmt"
	"os"
	"testing"

	f "github.com/kubernetes-sigs/mcp-lifecycle-operator/test/e2e/framework"
	"github.com/kubernetes-sigs/mcp-lifecycle-operator/test/e2e/framework/labels/category"
	"github.com/kubernetes-sigs/mcp-lifecycle-operator/test/e2e/framework/labels/speed"
	"sigs.k8s.io/e2e-framework/pkg/env"
	"sigs.k8s.io/e2e-framework/pkg/envconf"
	"sigs.k8s.io/e2e-framework/pkg/features"
)

func TestMain(m *testing.M) {
	f.RegisterProfileFlag()
	if _, err := envconf.NewFromFlags(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

func TestUpgradeSmokeSelection(t *testing.T) {
	testenv := env.NewWithConfig(envconf.New().WithLabels(f.ResolveProfile()))
	for _, check := range []struct{ name, category, speed string }{
		{"fast_lifecycle", category.Lifecycle, speed.Fast},
		{"moderate_networking", category.Networking, speed.Moderate},
		{"slow_dsc_toggle", category.Lifecycle, speed.Slow},
	} {
		testenv.Test(t, features.New(check.name).
			WithLabel(category.Label, check.category).
			WithLabel(speed.Label, check.speed).
			Assess("check", func(ctx context.Context, t *testing.T, _ *envconf.Config) context.Context {
				t.Log("ASSESSMENT_ENTERED")
				if check.speed == speed.Moderate && os.Getenv("FAIL_MODERATE_ASSESSMENT") == "1" {
					t.Fatal("deliberate moderate assessment failure")
				}
				return ctx
			}).Feature())
	}
}
