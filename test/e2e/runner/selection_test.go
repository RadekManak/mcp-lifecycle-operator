package runner

import (
	"context"
	"encoding/xml"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLabelSelectionReportingIntegration(t *testing.T) {
	dir := t.TempDir()
	gotestsum := buildTimeoutTool(t, dir, "gotestsum", "build", "gotest.tools/gotestsum")
	converter := buildTimeoutTool(t, dir, "test2json", "build", "cmd/test2json")
	fixture := buildTimeoutTool(t, dir, "selection", "test", "-c", "./testdata/selection")
	helper := buildTimeoutTool(t, dir, "runner", "build", "./testdata/timeout-runner")
	t.Setenv("E2E_GOTESTSUM_BIN", gotestsum)
	t.Setenv("E2E_TEST2JSON_BIN", converter)
	t.Setenv("E2E_RESULTS_DIR", "results")
	t.Setenv("RUNNER_FIXTURE_PACKAGES", "selection="+fixture)
	unsetTimeoutEnv(t)

	for _, mode := range []string{"rhoai", "verbatim"} {
		for _, fail := range []string{"false", "true"} {
			t.Run(mode+"/fail="+fail, func(t *testing.T) {
				artifacts := t.TempDir()
				t.Setenv("ARTIFACTS", artifacts)
				t.Setenv("E2E_JUNIT_REPORT_MODE", mode)
				t.Setenv("SELECTION_FIXTURE_FAIL", fail)
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				output, err := exec.CommandContext(ctx, helper).CombinedOutput()
				if ctx.Err() != nil || (err != nil) != (fail == "true") {
					t.Fatalf("runner error = %v, deadline = %v\n%s", err, ctx.Err(), output)
				}
				data, err := os.ReadFile(filepath.Join(artifacts, "results", "junit.xml"))
				if err != nil {
					t.Fatal(err)
				}
				var report struct {
					Tests  int `xml:"tests,attr"`
					Suites []struct {
						Tests    int `xml:"tests,attr"`
						Skipped  int `xml:"skipped,attr"`
						Failures int `xml:"failures,attr"`
						Cases    []struct {
							Name    string    `xml:"name,attr"`
							Failure *struct{} `xml:"failure"`
							Skip    *struct {
								Message string `xml:"message,attr"`
							} `xml:"skipped"`
						} `xml:"testcase"`
					} `xml:"testsuite"`
				}
				if err := xml.Unmarshal(data, &report); err != nil {
					t.Fatal(err)
				}
				if report.Tests != 5 || len(report.Suites) != 1 || report.Suites[0].Tests != 5 || report.Suites[0].Skipped != 2 {
					t.Fatalf("unexpected report counters: %s", data)
				}
				if (report.Suites[0].Failures > 0) != (fail == "true") {
					t.Fatalf("failure status changed: %s", data)
				}
				status := "pass"
				if fail == "true" {
					status = "fail"
				}
				want := map[string]string{
					"selection/TestSelection":                       status,
					"selection/TestSelection/selected":              status,
					"selection/TestSelection/selected/result":       status,
					"selection/TestSelection/selected/runtime_skip": "network unavailable",
					"selection/TestRuntimeSkippedParent":            "parent runtime prerequisite unavailable",
				}
				actual := make(map[string]string)
				for _, testcase := range report.Suites[0].Cases {
					switch {
					case testcase.Failure != nil:
						actual[testcase.Name] = "fail"
					case testcase.Skip != nil:
						reason := want[testcase.Name]
						if reason != "" && strings.Contains(testcase.Skip.Message, reason) {
							actual[testcase.Name] = reason
						} else {
							actual[testcase.Name] = testcase.Skip.Message
						}
					default:
						actual[testcase.Name] = "pass"
					}
				}
				if len(report.Suites[0].Cases) != len(want) || !maps.Equal(actual, want) {
					t.Fatalf("case outcomes = %v, want %v", actual, want)
				}
				raw, err := os.ReadFile(filepath.Join(artifacts, "results", "log.jsonl"))
				if err != nil {
					t.Fatal(err)
				}
				for _, reason := range []string{"unmatched labels", "--skip-lables", "network unavailable"} {
					if !strings.Contains(string(raw), reason) {
						t.Errorf("raw JSON lost %q", reason)
					}
				}
			})
		}
	}
}
