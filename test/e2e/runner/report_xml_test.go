package runner

import (
	"encoding/xml"
	"fmt"
	"strings"
	"testing"
)

func TestTransformJUnitReportLabelSelectionSkips(t *testing.T) {
	for _, mode := range []junitReportMode{junitReportModeRhoAI, junitReportModeVerbatim} {
		t.Run(string(mode), func(t *testing.T) {
			cases := []struct {
				name    string
				content string
				remove  bool
			}{
				{"unmatched", `<skipped message="=== RUN Test/unmatched&#xA;    selection_test.go:25: Skipping feature &quot;feature&quot;: unmatched labels &quot;[speed=[slow]]&quot;&#xA;--- SKIP: Test/unmatched (0.00s)"/>`, true},
				{"excluded", `<skipped message="    selection_test.go:25: Skipping feature &quot;feature&quot;: matched label provided in --skip-lables &quot;speed=[slow]&quot;"/>`, true},
				{"runtime", `<skipped message="network unavailable"/>`, false},
				{"expected", `<skipped message="SKIP_EXPECTED_ARM_ONLY unavailable on this architecture"/>`, false},
				{"empty", `<skipped/>`, false},
				{"name-filter", `<skipped message="Skipping feature &quot;feature&quot;: name not matched"/>`, false},
				{"similar", `<skipped message="runtime check: Skipping feature &quot;feature&quot;: unmatched labels &quot;slow&quot;"/>`, false},
				{"similar-with-location", `<skipped message="runtime check at runtime.go:20: Skipping feature &quot;feature&quot;: unmatched labels &quot;slow&quot;"/>`, false},
				{"failure", `<skipped message="Skipping feature &quot;feature&quot;: unmatched labels &quot;slow&quot;"/><failure message="failed"/>`, false},
				{"error", `<skipped message="Skipping feature &quot;feature&quot;: unmatched labels &quot;slow&quot;"/><error message="failed"/>`, false},
			}
			var input strings.Builder
			fmt.Fprintf(&input, `<testsuites tests="%d" skipped="%d" failures="1" errors="1" time="4"><testsuite name="pkg" tests="%d" skipped="%d" failures="1" errors="1" time="4">`, len(cases)+1, len(cases), len(cases)+1, len(cases))
			input.WriteString(`<testcase name="Test"/>`)
			for _, tc := range cases {
				fmt.Fprintf(&input, `<testcase name="Test/%s">%s</testcase>`, tc.name, tc.content)
			}
			input.WriteString(`</testsuite><testsuite name="empty" tests="0"/></testsuites>`)
			output, err := transformJUnitReport([]byte(input.String()), junitReportConfig{mode: mode, component: "component"})
			if err != nil {
				t.Fatal(err)
			}
			var report struct {
				Tests   int `xml:"tests,attr"`
				Skipped int `xml:"skipped,attr"`
				Suites  []struct {
					Tests    int    `xml:"tests,attr"`
					Skipped  int    `xml:"skipped,attr"`
					Failures int    `xml:"failures,attr"`
					Errors   int    `xml:"errors,attr"`
					Time     string `xml:"time,attr"`
					Cases    []struct {
						Name string `xml:"name,attr"`
					} `xml:"testcase"`
				} `xml:"testsuite"`
			}
			if err := xml.Unmarshal(output, &report); err != nil {
				t.Fatal(err)
			}
			kept := len(cases) - 2
			if len(report.Suites) == 0 || report.Tests != kept+1 || report.Skipped != kept || report.Suites[0].Tests != kept+1 || report.Suites[0].Skipped != kept {
				t.Fatalf("incorrect filtered counts: %s", output)
			}
			suite := report.Suites[0]
			if suite.Failures != 1 || suite.Errors != 1 || suite.Time != "4" || len(suite.Cases) != kept+1 || suite.Cases[0].Name != "pkg/Test" {
				t.Fatalf("unrelated results changed: %s", output)
			}
			for _, tc := range cases {
				found := false
				for _, testcase := range suite.Cases {
					found = found || testcase.Name == "pkg/Test/"+tc.name
				}
				if found == tc.remove {
					t.Errorf("case %s retained = %v, want %v", tc.name, found, !tc.remove)
				}
			}
			if mode == junitReportModeVerbatim && len(report.Suites) != 2 {
				t.Fatalf("empty suite removed: %s", output)
			}
		})
	}
}

func TestTransformJUnitReportSelectionSkipOwnership(t *testing.T) {
	const diagnostic = `    feature.go:10: Skipping feature &quot;child &amp; &quot;quoted&quot;&quot;: unmatched labels &quot;[z=[last], a=[first]]&quot;`
	for _, tc := range []struct {
		name, message string
		remove        bool
	}{
		{"parent with inherited output", "=== RUN   Test&#xA;runtime skip&#xA;=== RUN   Test/child&#xA;" + diagnostic, false},
		{"no parent marker", "runtime skip&#xA;=== RUN   Test/child&#xA;" + diagnostic, false},
		{"unattributed among runtime output", "runtime skip&#xA;" + diagnostic, false},
		{"unattributed before marker", diagnostic + "&#xA;=== NAME  Test/child&#xA;unrelated output", false},
		{"child continuation", "=== RUN   Test&#xA;=== CONT  Test/child&#xA;" + diagnostic, false},
		{"parent continuation", "=== RUN   Test/child&#xA;=== CONT  Test&#xA;" + diagnostic, true},
		{"child name", "=== RUN   Test&#xA;=== NAME  Test/child&#xA;" + diagnostic, false},
		{"parent name", "=== RUN   Test/child&#xA;=== NAME  Test&#xA;" + diagnostic, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := `<testsuites tests="2"><testsuite tests="2" skipped="2"><testcase name="Test"><skipped message="` + tc.message + `"/></testcase><testcase name="Test/child"><skipped message="=== RUN   Test/child&#xA;` + diagnostic + `"/></testcase></testsuite></testsuites>`
			output, err := transformJUnitReport([]byte(input), junitReportConfig{mode: junitReportModeVerbatim})
			if err != nil {
				t.Fatal(err)
			}
			wantCount := 1
			if tc.remove {
				wantCount = 0
			}
			if strings.Count(string(output), "<testcase ") != wantCount || strings.Contains(string(output), `name="Test/child"`) {
				t.Fatalf("expected %d retained cases: %s", wantCount, output)
			}
		})
	}
}

func TestTransformJUnitReportNestedSelectionSkipCounters(t *testing.T) {
	input := `<testsuites tests="2" skipped="1"><testsuite name="outer" tests="2"><testsuite name="inner" tests="1" skipped="1"><testcase name="excluded"><skipped message="Skipping feature &quot;excluded&quot;: unmatched labels &quot;[speed=[slow]]&quot;"/></testcase></testsuite><testsuite name="TestMain" tests="0" failures="1"><testcase name="synthetic"><failure/></testcase></testsuite><testcase name="passed"/></testsuite></testsuites>`
	for _, mode := range []junitReportMode{junitReportModeRhoAI, junitReportModeVerbatim} {
		t.Run(string(mode), func(t *testing.T) {
			output, err := transformJUnitReport([]byte(input), junitReportConfig{mode: mode})
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{`tests="1" skipped="0"`, `name="inner" tests="0" skipped="0"`, `name="TestMain" tests="0" failures="1"`, `name="TestMain/synthetic"`, `name="outer/passed"`} {
				if !strings.Contains(string(output), want) {
					t.Errorf("missing %s in %s", want, output)
				}
			}
			if strings.Count(string(output), "skipped=") != 2 {
				t.Fatalf("unexpected skipped counters: %s", output)
			}
		})
	}
}

func TestTransformJUnitReportSelectionSkipCounters(t *testing.T) {
	for _, tc := range []struct {
		name, rootAttrs, suiteAttrs string
		invalid                     bool
	}{
		{"all excluded", `tests="1"`, `tests="1" skipped="1"`, false},
		{"absent optional counters", `tests="1"`, `tests="1"`, false},
		{"malformed", `tests="1"`, `tests="invalid" skipped="1"`, true},
		{"underflow", `tests="0"`, `tests="1" skipped="1"`, true},
		{"skipped underflow", `tests="1"`, `tests="1" skipped="0"`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := fmt.Sprintf(`<testsuites %s><testsuite name="pkg" %s><testcase name="Test/feature"><skipped message="Skipping feature &quot;feature&quot;: unmatched labels &quot;slow&quot;"/></testcase></testsuite></testsuites>`, tc.rootAttrs, tc.suiteAttrs)
			output, err := transformJUnitReport([]byte(input), junitReportConfig{mode: junitReportModeVerbatim})
			if (err != nil) != tc.invalid {
				t.Fatalf("error = %v, invalid = %v", err, tc.invalid)
			}
			if !tc.invalid && (strings.Contains(string(output), "<testcase") || !strings.Contains(string(output), `tests="0"`)) {
				t.Fatalf("expected empty report with zero count: %s", output)
			}
		})
	}
}

func TestTransformJUnitReportMergesSuitePropertiesBeforeTestcases(t *testing.T) {
	input := `<testsuites><testsuite name="first"><properties><property name="one" value="1"/></properties><testcase name="first-case"/></testsuite><testsuite name="second"><properties><property name="two" value="2"/></properties><testcase name="second-case"/></testsuite></testsuites>`

	output, err := transformJUnitReport([]byte(input), junitReportConfig{mode: junitReportModeRhoAI, component: "component"})
	if err != nil {
		t.Fatal(err)
	}

	var report struct {
		Suite struct {
			Properties []struct {
				Name  string `xml:"name,attr"`
				Value string `xml:"value,attr"`
			} `xml:"properties>property"`
			Cases []struct {
				Name string `xml:"name,attr"`
			} `xml:"testcase"`
		} `xml:"testsuite"`
	}
	if err := xml.Unmarshal(output, &report); err != nil {
		t.Fatal(err)
	}

	if len(report.Suite.Properties) != 2 {
		t.Fatalf("expected both suite properties, got %+v", report.Suite.Properties)
	}
	if report.Suite.Properties[0].Name != "one" || report.Suite.Properties[1].Name != "two" {
		t.Fatalf("properties were not retained in source order: %+v", report.Suite.Properties)
	}
	if len(report.Suite.Cases) != 2 || report.Suite.Cases[0].Name != "first/first-case" || report.Suite.Cases[1].Name != "second/second-case" {
		t.Fatalf("testcase order was not preserved: %+v", report.Suite.Cases)
	}
	if strings.Count(string(output), "<properties>") != 1 || strings.Index(string(output), "<properties>") > strings.Index(string(output), "<testcase") {
		t.Fatalf("expected one properties block before testcases: %s", output)
	}
}
