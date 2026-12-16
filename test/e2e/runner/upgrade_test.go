package runner

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func upgradeEnv(t *testing.T, phase string) {
	t.Helper()
	for key, value := range map[string]string{
		upgradePhaseEnv: phase, "E2E_COUNT": "1", "E2E_PACKAGE_TIMEOUT": "20m",
		"UPGRADE_TEST_RUN_ID": "example-run", "MCPLO_SOURCE_VERSION": "3.6", "MCPLO_TARGET_VERSION": "3.7",
	} {
		t.Setenv(key, value)
	}
}

func dedicatedUpgradeArgs(phase string, args []string, count string) ([]string, error) {
	r := &Runner{}
	if err := r.initialize(); err != nil {
		return nil, err
	}
	r.TestCount = count
	return r.dedicatedUpgradeArgs(phase, args)
}

func TestDedicatedUpgradeDispatch(t *testing.T) {
	for _, tc := range []struct {
		phase, test string
	}{
		{"pre", "TestPreUpgrade"}, {"post", "TestPostUpgrade"},
	} {
		t.Run(tc.phase, func(t *testing.T) {
			upgradeEnv(t, tc.phase)
			profile := "-profile=" + tc.phase + "-upgrade"
			want := profile + " -test.run=^" + tc.test + "$"
			selected, err := dedicatedUpgradeArgs(tc.phase, []string{profile}, "1")
			if err != nil || strings.Join(selected, " ") != want {
				t.Fatalf("selection = %v, %v; want %s", selected, err, want)
			}
			for _, input := range [][]string{
				nil, {"-profile=upgrade"}, {profile, profile}, {profile, "-test.run=TestPre"},
				{profile, "-test.skip=Upgrade"}, {profile, "-test.list=.*"}, {profile, "-test.cpu=1,2"},
				{profile, "-test.count=2"}, {profile, "-dry-run"}, {profile, "-test.timeout=0"},
			} {
				if _, err := dedicatedUpgradeArgs(tc.phase, input, "1"); err == nil {
					t.Errorf("unexpected acceptance of %v", input)
				}
			}
			if _, err := dedicatedUpgradeArgs(tc.phase, []string{profile}, "2"); err == nil {
				t.Error("repeated execution accepted")
			}
			t.Setenv("E2E_PACKAGE_TIMEOUT", "0s")
			if _, err := dedicatedUpgradeArgs(tc.phase, []string{profile}, "1"); err == nil {
				t.Error("nonpositive timeout accepted")
			}
			t.Setenv("E2E_PACKAGE_TIMEOUT", "20m")
			t.Setenv("MCPLO_TARGET_VERSION", "")
			if _, err := dedicatedUpgradeArgs(tc.phase, []string{profile}, "1"); err == nil {
				t.Error("missing target version accepted")
			}
		})
	}
	upgradeEnv(t, "unknown")
	if result := New().Run(nil); result.ExitCode == 0 {
		t.Error("unknown phase succeeded")
	}
}

func TestDedicatedUpgradeRequiresConfiguredTimeout(t *testing.T) {
	upgradeEnv(t, "pre")
	if err := os.Unsetenv("E2E_PACKAGE_TIMEOUT"); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	r := New()
	r.Stderr = &stderr
	for range 2 {
		stderr.Reset()
		if result := r.Run([]string{"exec", "-profile=pre-upgrade"}); result.ExitCode == 0 ||
			!strings.Contains(stderr.String(), "explicit positive E2E_PACKAGE_TIMEOUT") {
			t.Fatalf("implicit timeout accepted: %+v, %s", result, &stderr)
		}
	}
}

func TestDedicatedUpgradeObserver(t *testing.T) {
	upgradeEnv(t, "observe")
	const selector = "-test.run=^TestUpgradeAvailabilityObserver$"
	t.Setenv("MCPLO_OBSERVER_ID", " ")
	if _, err := dedicatedUpgradeArgs("observe", nil, "1"); err == nil {
		t.Fatal("empty observer identity accepted")
	}
	t.Setenv("MCPLO_OBSERVER_ID", "observer-1")
	for _, args := range [][]string{nil, {selector}} {
		got, err := dedicatedUpgradeArgs("observe", args, "1")
		if err != nil || len(got) != 1 || got[0] != selector {
			t.Fatalf("observer selection for %v = %v, %v", args, got, err)
		}
	}
	for _, args := range [][]string{{"-profile=pre-upgrade"}, {"-profile="}, {"-test.run=TestUpgrade"}, {selector, selector}, {"-test.skip=.*"}} {
		if _, err := dedicatedUpgradeArgs("observe", args, "1"); err == nil {
			t.Errorf("observer accepted %v", args)
		}
	}
}

func TestPackagedOrchestratedUpgradeRejected(t *testing.T) {
	t.Setenv(upgradePhaseEnv, "")
	for _, args := range [][]string{
		{"exec", "-profile=upgrade"},
		{"exec", "--profile", "upgrade"},
		{"exec", "-test.short", "-profile", "upgrade"},
		{"exec", "-logtostderr", "-profile=upgrade"},
	} {
		var stderr bytes.Buffer
		runner := New()
		runner.Stderr = &stderr
		if result := runner.Run(args); result.ExitCode == 0 || !strings.Contains(stderr.String(), "orchestrated upgrade profile") {
			t.Errorf("expected explicit rejection of %v: %+v, %s", args, result, &stderr)
		}
	}
	for _, args := range [][]string{
		{"-test.run", "-profile=upgrade"},
		{"--", "-profile=upgrade"},
		{"positional", "-profile=upgrade"},
	} {
		if _, err := mapRegularTestFlags(args); err != nil {
			t.Errorf("parsed a non-flag as an upgrade profile: %v", args)
		}
	}
}

func TestDedicatedUpgradeSelfExecPropagatesFailure(t *testing.T) {
	upgradeEnv(t, "pre")
	dir := t.TempDir()
	t.Setenv("ARTIFACTS", "")
	t.Setenv("E2E_RESULTS_DIR", "")
	if err := os.Unsetenv("E2E_PACKAGE_TIMEOUT"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MCPLO_TEST_RUNNER_CHILD", "1")
	t.Setenv("MCPLO_TEST_BINARY", os.Args[0])

	writeScript := func(name, script string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	t.Setenv("E2E_TEST2JSON_BIN", writeScript("test2json", `
printf '%s\n' "$@" "$MCPLO_UPGRADE_RESULTS_PATH"
shift 3
exec "$@"
`))
	var stdout bytes.Buffer
	r := New()
	r.Stdout = &stdout
	r.ArtifactsDir, r.ResultsDir = dir, "pre"
	r.TestTimeout = 20 * time.Minute
	r.UpgradeBinary = writeScript("hook", "exit 23\n")
	r.selfPath = writeScript("runner", `exec "$MCPLO_TEST_BINARY" -test.run='^TestUpgradeRunnerChild$' -- "$@"`)
	r.GotestsumBin = writeScript("gotestsum", `
while [ "$1" != -- ]; do shift; done
shift
exec "$@"
`)
	result := r.Run([]string{"-profile=pre-upgrade"})
	if result.ExitCode != 23 {
		t.Fatalf("exit = %d, want 23; stdout: %s", result.ExitCode, &stdout)
	}
	want := "-t\n-p\nupgrade\n" + r.UpgradeBinary + "\n-test.timeout=20m0s\n-test.count=1\n-test.v=test2json\n-profile=pre-upgrade\n-test.run=^TestPreUpgrade$\n" + filepath.Join(dir, "pre") + "\n"
	if stdout.String() != want {
		t.Fatalf("test2json invocation = %q, want %q", stdout.String(), want)
	}
}

func TestUpgradeRunnerChild(t *testing.T) {
	if os.Getenv("MCPLO_TEST_RUNNER_CHILD") == "1" {
		for i, arg := range os.Args {
			if arg == "--" {
				os.Exit(New().Run(os.Args[i+1:]).ExitCode)
			}
		}
		t.Fatal("raw-command args missing")
	}
}
