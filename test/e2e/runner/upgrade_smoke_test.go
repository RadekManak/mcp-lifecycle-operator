package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	e2eflags "sigs.k8s.io/e2e-framework/pkg/flags"
)

func TestRegularFlagRegistrationParity(t *testing.T) {
	// The framework registers flags on CommandLine. Parse no arguments so the
	// testing flag values can be reused without changing the active test run.
	original := flag.CommandLine
	registered := flag.NewFlagSet(t.Name(), flag.ContinueOnError)
	original.VisitAll(func(f *flag.Flag) {
		registered.Var(f.Value, f.Name, f.Usage)
	})
	flag.CommandLine = registered
	t.Cleanup(func() { flag.CommandLine = original })
	if _, err := e2eflags.ParseArgs(nil); err != nil {
		t.Fatal(err)
	}

	registered.VisitAll(func(f *flag.Flag) {
		boolean, ok := f.Value.(interface{ IsBoolFlag() bool })
		if want := ok && boolean.IsBoolFlag(); isBooleanTestFlag(f.Name) != want {
			t.Errorf("runner and packaged test parser disagree on whether -%s is boolean (want %t)", f.Name, want)
		}
	})
}

func TestRegularProfileDispatch(t *testing.T) {
	unsetTimeoutEnv(t)
	t.Setenv("E2E_COUNT", "1")
	t.Setenv("E2E_TEST2JSON_BIN", "")
	for _, tc := range []struct {
		name     string
		args     []string
		want     []string
		conflict bool
	}{
		{name: "no profile"},
		{name: "pre equals", args: []string{"-profile=pre-upgrade"}, want: []string{"-profile=upgrade-smoke"}},
		{name: "post separate", args: []string{"-profile", "post-upgrade"}, want: []string{"-profile", "upgrade-smoke"}},
		{name: "pre double dash", args: []string{"--profile", "pre-upgrade"}, want: []string{"--profile", "upgrade-smoke"}},
		{name: "post double dash", args: []string{"--profile=post-upgrade"}, want: []string{"--profile=upgrade-smoke"}},
		{name: "logging boolean before inline gate", args: []string{"-alsologtostderr", "-profile=pre-upgrade"}, want: []string{"-alsologtostderr", "-profile=upgrade-smoke"}},
		{name: "logging boolean before separate gate", args: []string{"-skip_headers", "-profile", "post-upgrade"}, want: []string{"-skip_headers", "-profile", "upgrade-smoke"}},
		{name: "repeat", args: []string{"-profile=pre-upgrade", "--profile", "pre-upgrade"}, want: []string{"-profile=upgrade-smoke", "--profile", "upgrade-smoke"}},
		{name: "conflicting gates", args: []string{"-profile=pre-upgrade", "--profile=post-upgrade"}, conflict: true},
		{name: "logging boolean before conflict", args: []string{"-logtostderr", "-profile=pre-upgrade", "--profile", "post-upgrade"}, conflict: true},
		{name: "conflicting ordinary profiles", args: []string{"-profile=tier1", "--profile", "smoke"}, conflict: true},
		{name: "conflicting empty profile", args: []string{"-profile=", "--profile=pre-upgrade"}, conflict: true},
		{name: "terminator", args: []string{"-profile=post-upgrade", "--", "-profile=pre-upgrade"}, want: []string{"-profile=upgrade-smoke", "--", "-profile=pre-upgrade"}},
		{name: "positional", args: []string{"positional", "-profile=pre-upgrade"}, want: []string{"positional", "-profile=pre-upgrade"}},
		{name: "unrelated values", args: []string{"-test.run", "-profile=pre-upgrade", "-test.short", "-feature", "--profile", "--profile=post-upgrade"}, want: []string{"-test.run", "-profile=pre-upgrade", "-test.short", "-feature", "--profile", "--profile=upgrade-smoke"}},
		{name: "logging string consumes a flag-like value", args: []string{"-log_file", "-profile=pre-upgrade", "--profile", "post-upgrade"}, want: []string{"-log_file", "-profile=pre-upgrade", "--profile", "upgrade-smoke"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertRegularProfileDispatch(t, tc.args, tc.want, tc.conflict)
		})
	}
	for _, name := range []string{"smoke", "extended", "sanity", "tier1", "tier2", "tier3", "gateway-kuadrant", "gateway-httproute", "upgrade", "unrecognized"} {
		t.Run(name, func(t *testing.T) {
			args := []string{"-profile=" + name}
			assertRegularProfileDispatch(t, args, args, false)
		})
	}
}

func assertRegularProfileDispatch(t *testing.T, args, want []string, conflict bool) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	r := &Runner{
		Stdout: &stdout, Stderr: &stderr,
		Test2JSONBin: writeTimeoutScript(t, t.TempDir(), "converter", "printf '%s\\n' \"$@\"\n"),
		Packages:     []TestPackage{{Name: "e2e", Binary: "/e2e/tests"}},
	}
	invocation := append([]string{"exec"}, args...)
	result := r.Run(invocation)
	if conflict {
		if result.ExitCode == 0 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "conflicting -profile values") {
			t.Fatalf("conflict result = %+v, stdout = %q, stderr = %q", result, &stdout, &stderr)
		}
		return
	}
	want = append([]string{"-t", "-p", "e2e", "/e2e/tests", "-test.timeout=1h0m0s", "-test.count=1", "-test.v=test2json"}, want...)
	if result.ExitCode != 0 || stdout.String() != strings.Join(want, "\n")+"\n" || !slices.Equal(invocation[1:], args) {
		t.Fatalf("result = %+v, got %q, want %q, stderr = %q", result, &stdout, want, &stderr)
	}
}

func TestPackagedUpgradeSmokeAssessments(t *testing.T) {
	dir := t.TempDir()
	gotestsum, err := exec.LookPath("gotestsum")
	if err != nil {
		gotestsum = buildTimeoutTool(t, dir, "gotestsum", "build", "gotest.tools/gotestsum")
	}
	converter := buildTimeoutTool(t, dir, "test2json", "build", "cmd/test2json")
	fixture := buildTimeoutTool(t, dir, "fixture", "test", "-c", "./testdata/upgrade-smoke")
	const packages = "-X github.com/kubernetes-sigs/mcp-lifecycle-operator/test/e2e/runner.TestPackages=e2e="
	entrypoint := buildTimeoutTool(t, dir, "e2e-run", "build", "-ldflags", packages+fixture, "../cmd/run")
	t.Setenv("E2E_GOTESTSUM_BIN", gotestsum)
	t.Setenv("E2E_TEST2JSON_BIN", converter)
	t.Setenv("E2E_COUNT", "1")
	t.Setenv("E2E_RESULTS_DIR", "results")
	unsetTimeoutEnv(t)

	const fast = "TestUpgradeSmokeSelection/fast_lifecycle/check"
	const moderate = "TestUpgradeSmokeSelection/moderate_networking/check"
	const slow = "TestUpgradeSmokeSelection/slow_dsc_toggle/check"
	for _, tc := range []struct {
		name string
		args []string
		want []string
		fail bool
	}{
		{name: "pre", args: []string{"-alsologtostderr", "-profile=pre-upgrade"}, want: []string{fast, moderate}},
		{name: "post", args: []string{"-skip_headers", "--profile", "post-upgrade"}, want: []string{fast, moderate}},
		{name: "ordinary smoke", args: []string{"-profile=smoke"}, want: []string{fast}},
		{name: "moderate failure", args: []string{"-profile=post-upgrade"}, want: []string{fast, moderate}, fail: true},
		{name: "no profile", args: []string{"--", "-profile=pre-upgrade"}, want: []string{fast, moderate, slow}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			artifacts := t.TempDir()
			t.Setenv("ARTIFACTS", artifacts)
			t.Setenv("FAIL_MODERATE_ASSESSMENT", "0")
			if tc.fail {
				t.Setenv("FAIL_MODERATE_ASSESSMENT", "1")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if output, err := exec.CommandContext(ctx, entrypoint, tc.args...).CombinedOutput(); ctx.Err() != nil || (err != nil) != tc.fail {
				t.Fatalf("runner: %v\n%s", err, output)
			}

			data, err := os.ReadFile(filepath.Join(artifacts, "results", "log.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			var entered []string
			var moderateFailed bool
			for line := range bytes.SplitSeq(bytes.TrimSpace(data), []byte("\n")) {
				var event struct{ Test, Action, Output string }
				if err := json.Unmarshal(line, &event); err != nil {
					t.Fatal(err)
				}
				if event.Action == "output" && strings.Contains(event.Output, "ASSESSMENT_ENTERED") {
					entered = append(entered, event.Test)
				}
				if event.Action == "fail" && event.Test == moderate {
					moderateFailed = true
				}
			}
			if !slices.Equal(entered, tc.want) || moderateFailed != tc.fail {
				t.Fatalf("entered %v, want %v, moderate assessment failed = %v", entered, tc.want, moderateFailed)
			}
		})
	}
}
