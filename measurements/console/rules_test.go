package main

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/free5gc/openapi/models"
	"github.com/free5gc/pcf/pkg/factory"
)

const repoPCFConfig = "../../config/pcfcfg.yaml"

func readRepoPCFConfig(t *testing.T) []byte {
	t.Helper()
	content, err := os.ReadFile(repoPCFConfig)
	if err != nil {
		t.Fatal(err)
	}
	return content
}

// withUsageMonitoring returns the repository's pcfcfg.yaml with block as its usageMonitoring block.
func withUsageMonitoring(t *testing.T, block string) []byte {
	t.Helper()
	lines, start, end, err := usageMonitoringBlock(readRepoPCFConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	return []byte(strings.Join(lines[:start], "") + block + strings.Join(lines[end:], ""))
}

func writeTemp(t *testing.T, content []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "pcfcfg.yaml")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func expectOutput(t *testing.T, path string, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := runExpect(append([]string{"--pcfcfg", path}, args...), &out)
	return out.String(), err
}

const profileBlock = `  usageMonitoring:
    throttlingRules:
      - remainingPercent: 50
        sessionAmbr:
          uplink: 10 Mbps
          downlink: 10 Mbps
      - remainingPercent: 0
        sessionAmbr:
          uplink: 1 Mbps
          downlink: 1 Mbps
    throttlingProfiles:
      - dnn: ims
        throttlingRules:
          - remainingPercent: 50
            sessionAmbr:
              uplink: 2 Mbps
              downlink: 2 Mbps
      - dnn: internet
        snssai:
          sst: 1
          sd: "010203"
        throttlingRules:
%s
`

func rulesYAML(rules ...[3]string) string {
	var b strings.Builder
	for _, r := range rules {
		b.WriteString("          - remainingPercent: " + r[0] + "\n")
		b.WriteString("            sessionAmbr:\n")
		b.WriteString("              uplink: " + r[1] + "\n")
		b.WriteString("              downlink: " + r[2] + "\n")
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func TestExpectRepositoryConfig(t *testing.T) {
	out, err := expectOutput(t, repoPCFConfig)
	if err != nil {
		t.Fatal(err)
	}
	if want := "mid 10000 10000\nlow 1000 1000\n"; out != want {
		t.Errorf("expect = %q, want %q", out, want)
	}
}

func TestExpect(t *testing.T) {
	for _, tc := range []struct {
		name  string
		rules []([3]string)
		want  string
	}{
		{
			name:  "three rules",
			rules: [][3]string{{"75", "15 Mbps", "15 Mbps"}, {"0", "1 Mbps", "1 Mbps"}, {"40", "8 Mbps", "5 Mbps"}},
			want:  "step1 15000 15000\nstep2 8000 5000\nstep3 1000 1000\n",
		},
		{
			name:  "rule of 100% applies from the start",
			rules: [][3]string{{"100", "20 Mbps", "20 Mbps"}, {"50", "10 Mbps", "10 Mbps"}, {"0", "1 Mbps", "1 Mbps"}},
			want:  "mid 10000 10000\nlow 1000 1000\n",
		},
		{
			name:  "first rule equal to the rule of 100%",
			rules: [][3]string{{"100", "10 Mbps", "10 Mbps"}, {"50", "10000 Kbps", "10 Mbps"}, {"0", "1 Mbps", "1 Mbps"}},
			want:  "step1 1000 1000\n",
		},
		{
			name: "adjacent rules with the same rate",
			rules: [][3]string{
				{"75", "10 Mbps", "10 Mbps"}, {"50", "10000 Kbps", "10 Mbps"}, {"25", "1 Mbps", "1 Mbps"}, {"0", "1 Mbps", "1 Mbps"},
			},
			want: "mid 10000 10000\nlow 1000 1000\n",
		},
		{
			name:  "uplink alone changes",
			rules: [][3]string{{"50", "10 Mbps", "10 Mbps"}, {"0", "1 Mbps", "10 Mbps"}},
			want:  "mid 10000 10000\nlow 1000 10000\n",
		},
		{
			name:  "fractional rate",
			rules: [][3]string{{"50", "0.5 Mbps", "1.5 Mbps"}},
			want:  "step1 500 1500\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeTemp(t, withUsageMonitoring(t, strings.Replace(profileBlock, "%s", rulesYAML(tc.rules...), 1)))
			out, err := expectOutput(t, path)
			if err != nil {
				t.Fatal(err)
			}
			if out != tc.want {
				t.Errorf("expect = %q, want %q", out, tc.want)
			}
		})
	}
}

func TestExpectProfileOverridesDefaultRules(t *testing.T) {
	path := writeTemp(t, withUsageMonitoring(t, strings.Replace(profileBlock, "%s",
		rulesYAML([3]string{"60", "8 Mbps", "8 Mbps"}, [3]string{"0", "2 Mbps", "2 Mbps"}), 1)))
	cfg, err := readPCFConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		dnn     string
		snssai  *models.Snssai
		profile int
		want    string
	}{
		{"internet", demoSnssai(), 1, "mid 8000 8000\nlow 2000 2000\n"},
		{"INTERNET", &models.Snssai{Sst: 1, Sd: "010203"}, 1, "mid 8000 8000\nlow 2000 2000\n"},
		{"ims", demoSnssai(), 0, "step1 2000 2000\n"},
		{"internet", &models.Snssai{Sst: 1, Sd: "112233"}, -1, "mid 10000 10000\nlow 1000 1000\n"},
		{"internet", &models.Snssai{Sst: 2, Sd: "010203"}, -1, "mid 10000 10000\nlow 1000 1000\n"},
	} {
		rules, source := appliedRules(cfg, tc.dnn, tc.snssai)
		if source.Profile != tc.profile {
			t.Errorf("%s %+v: source %+v, want profile %d", tc.dnn, tc.snssai, source, tc.profile)
		}
		if want := cfg.GetThrottlingRulesForSession(tc.dnn, tc.snssai); !reflect.DeepEqual(rules, want) {
			t.Errorf("%s %+v: rules %+v, PCF applies %+v", tc.dnn, tc.snssai, rules, want)
		}
		out, err := expectOutput(t, path, "--dnn", tc.dnn, "--sst", strconv.Itoa(int(tc.snssai.Sst)), "--sd", tc.snssai.Sd)
		if err != nil || out != tc.want {
			t.Errorf("%s %+v: expect = %q, %v; want %q", tc.dnn, tc.snssai, out, err, tc.want)
		}
	}
	if _, source := appliedRules(cfg, demoDnn, demoSnssai()); source.Label != "throttlingProfiles[1] (internet, 1/010203)" {
		t.Errorf("label %q", source.Label)
	}
}

func TestExpectRejects(t *testing.T) {
	for _, tc := range []struct {
		name  string
		rules [][3]string
		want  string
	}{
		{"repeated percentage", [][3]string{{"50", "10 Mbps", "10 Mbps"}, {"50", "1 Mbps", "1 Mbps"}}, "repeated"},
		{"bit rate format", [][3]string{{"50", "10Mbps", "10 Mbps"}}, "is not a bit rate"},
		{"percentage out of range", [][3]string{{"101", "10 Mbps", "10 Mbps"}}, "not in 0..100"},
		{"not encodable on N1", [][3]string{{"50", "125001 bps", "10 Mbps"}}, "cannot be represented"},
		{"above the N2 maximum", [][3]string{{"50", "10 Mbps", "5 Tbps"}}, "cannot be represented"},
		{"no change", [][3]string{{"100", "10 Mbps", "10 Mbps"}, {"0", "10 Mbps", "10 Mbps"}}, "no throttling rule"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeTemp(t, withUsageMonitoring(t, strings.Replace(profileBlock, "%s", rulesYAML(tc.rules...), 1)))
			out, err := expectOutput(t, path)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("expect = %q, %v; want an error with %q", out, err, tc.want)
			}
			if out != "" {
				t.Errorf("expect printed %q before failing", out)
			}
		})
	}
}

func TestValidateConcurrently(t *testing.T) {
	content := readRepoPCFConfig(t)
	errs := make(chan error, 8)
	for range 8 {
		go func() {
			_, err := parsePCFConfig(content)
			errs <- err
		}()
	}
	for range 8 {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
}

func TestUsageBoundaries(t *testing.T) {
	cfg, err := readPCFConfig(repoPCFConfig)
	if err != nil {
		t.Fatal(err)
	}
	rules, _ := appliedRules(cfg, demoDnn, demoSnssai())
	got := usageBoundaries(52428800, rules)
	want := []boundary{
		{Bytes: 26214400, Percent: 50, Uplink: "10 Mbps", Downlink: "10 Mbps"},
		{Bytes: 0, Percent: 0, Uplink: "1 Mbps", Downlink: "1 Mbps"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("usageBoundaries = %+v, want %+v", got, want)
	}
	odd := usageBoundaries(101, []factory.ThrottlingRule{{RemainingPercent: 33}})
	if len(odd) != 2 || odd[0].Bytes != 33 || odd[1] != (boundary{}) {
		t.Errorf("usageBoundaries(101, 33%%) = %+v", odd)
	}
}

func TestReplaceRulesUnchanged(t *testing.T) {
	content := readRepoPCFConfig(t)
	cfg, err := readPCFConfig(repoPCFConfig)
	if err != nil {
		t.Fatal(err)
	}
	rules, source := appliedRules(cfg, demoDnn, demoSnssai())
	out, err := replaceRules(content, source.Profile, rules)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out, content) {
		t.Errorf("unchanged rules rewrote the file:\n%s", out)
	}
}

func rule(percent int64, ul, dl string) factory.ThrottlingRule {
	return factory.ThrottlingRule{RemainingPercent: percent, SessionAmbr: factory.SessionAmbr{Uplink: ul, Downlink: dl}}
}

func TestReplaceRules(t *testing.T) {
	content := readRepoPCFConfig(t)
	lines, start, end, err := usageMonitoringBlock(content)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(lines[start], "  usageMonitoring: # policy applied") || !strings.HasPrefix(lines[end], "logger:") {
		t.Fatalf("block %d..%d: %q .. %q", start, end, lines[start], lines[end])
	}
	before, after := strings.Join(lines[:start], ""), strings.Join(lines[end:], "")

	newRules := []factory.ThrottlingRule{rule(0, "1 Mbps", "1 Mbps"), rule(75, "8 Mbps", "8 Mbps"), rule(30, "4 Mbps", "2 Mbps")}
	out, err := replaceRules(content, 0, newRules)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(out), before) || !strings.HasSuffix(string(out), after) {
		t.Fatalf("content outside usageMonitoring changed:\n%s", out)
	}
	cfg, err := parsePCFConfig(out)
	if err != nil {
		t.Fatal(err)
	}
	rules, source := appliedRules(cfg, demoDnn, demoSnssai())
	wantRules := []factory.ThrottlingRule{newRules[1], newRules[2], newRules[0]}
	if source.Profile != 0 || !reflect.DeepEqual(rules, wantRules) {
		t.Errorf("rules %+v from %+v, want %+v", rules, source, wantRules)
	}
	if got := cfg.Configuration.UsageMonitoring.ThrottlingRules; !reflect.DeepEqual(got, []factory.ThrottlingRule{
		rule(50, "10 Mbps", "10 Mbps"), rule(0, "1 Mbps", "1 Mbps"),
	}) {
		t.Errorf("default rules changed: %+v", got)
	}
	for _, comment := range []string{
		"  usageMonitoring: # policy applied with usage monitoring control (TS 29.512 clause 4.2.6.5.3)\n",
		"    throttlingRules: # Session-AMBR once the remaining allowed usage is down to remainingPercent of the usage limit\n",
		"      - remainingPercent: 0 # allowed usage exhausted\n",
		"    # Profiles are checked in order. This profile matches one DNN and S-NSSAI.\n    throttlingProfiles:\n",
	} {
		if !strings.Contains(string(out), comment) {
			t.Errorf("comment lost: %q", comment)
		}
	}

	// The default rules: the "allowed usage exhausted" comment stays with the rule of 0%.
	out, err = replaceRules(content, -1, []factory.ThrottlingRule{rule(0, "2 Mbps", "2 Mbps"), rule(80, "5 Mbps", "5 Mbps")})
	if err != nil {
		t.Fatal(err)
	}
	want := "      - remainingPercent: 80\n        sessionAmbr:\n          uplink: 5 Mbps\n          downlink: 5 Mbps\n" +
		"      - remainingPercent: 0 # allowed usage exhausted\n        sessionAmbr:\n          uplink: 2 Mbps\n          downlink: 2 Mbps\n" +
		"    # Profiles are checked in order."
	if !strings.Contains(string(out), want) {
		t.Errorf("default rules not rewritten as expected:\n%s", out)
	}
	if _, err := parsePCFConfig(out); err != nil {
		t.Error(err)
	}
}

func TestReplaceRulesQuotesWhatYAMLWouldNotReadAsAString(t *testing.T) {
	out, err := replaceRules(readRepoPCFConfig(t), 0, []factory.ThrottlingRule{rule(50, "10", "yes"), rule(0, "1 Mbps", "a: b")})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`uplink: "10"`, `downlink: "yes"`, `downlink: "a: b"`, `uplink: 1 Mbps`} {
		if !strings.Contains(string(out), want) {
			t.Errorf("missing %s", want)
		}
	}
	cfg := &factory.Config{}
	if err := factory.InitConfigFactory(writeTemp(t, out), cfg); err != nil {
		t.Fatal(err)
	}
	rules, _ := appliedRules(cfg, demoDnn, demoSnssai())
	if rules[0].SessionAmbr.Uplink != "10" || rules[1].SessionAmbr.Downlink != "a: b" {
		t.Errorf("rules %+v", rules)
	}
}

func TestReplaceRulesRefusesUnknownEntries(t *testing.T) {
	content := withUsageMonitoring(t, "  usageMonitoring:\n    reportingLevel: SESSION\n    throttlingRules:\n"+
		"      - remainingPercent: 0\n        sessionAmbr:\n          uplink: 1 Mbps\n          downlink: 1 Mbps\n\n")
	if _, err := replaceRules(content, -1, nil); err == nil || !strings.Contains(err.Error(), "does not know") {
		t.Errorf("replaceRules = %v, want a refusal", err)
	}
	if _, err := replaceRules([]byte("configuration:\n  pcfName: PCF\n"), -1, nil); err == nil {
		t.Error("replaceRules accepted a file without usageMonitoring")
	}
}
