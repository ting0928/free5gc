package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type testServer struct {
	*server
	handler http.Handler
	pcfcfg  string
	netns   string
	runs    string
	runner  *fakeRunner
	clock   *fakeClock
}

func newTestServer(t *testing.T) *testServer {
	t.Helper()
	collector, runner, clock, runs, netns := newTestCollector(t)
	core := t.TempDir()
	if err := os.MkdirAll(filepath.Join(core, "config"), 0o700); err != nil {
		t.Fatal(err)
	}
	pcfcfg := filepath.Join(core, "config", "pcfcfg.yaml")
	if err := os.WriteFile(pcfcfg, readRepoPCFConfig(t), 0o644); err != nil {
		t.Fatal(err)
	}
	s := &server{
		CoreDir: core, RanDir: "/opt/free-ran-ue", GTP5GTunnel: "/opt/gtp5g-tunnel", SourceNS: "free5gc",
		RunsDir: runs, DemoScript: "/repo/measurements/demo.sh", Collector: collector,
		Now: func() time.Time { return time.Date(2026, 12, 9, 10, 30, 0, 0, time.Local) },
	}
	return &testServer{server: s, handler: s.handler(), pcfcfg: pcfcfg, netns: netns, runs: runs, runner: runner, clock: clock}
}

func (ts *testServer) do(t *testing.T, method, path string, body any) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(encoded)
	}
	request := httptest.NewRequest(method, "http://127.0.0.1:8088"+path, reader)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	recorder := httptest.NewRecorder()
	ts.handler.ServeHTTP(recorder, request)
	return recorder.Code, recorder.Body.Bytes()
}

func decode[T any](t *testing.T, data []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatalf("%v: %s", err, data)
	}
	return v
}

func TestCheckListen(t *testing.T) {
	for address, ok := range map[string]bool{
		"127.0.0.1:8088": true, "127.0.0.2:80": true, "[::1]:8088": true, "localhost:8088": true,
		"0.0.0.0:8088": false, ":8088": false, "192.168.1.10:8088": false, "[::]:8088": false, "example.com:80": false, "127.0.0.1": false,
	} {
		if err := checkListen(address); (err == nil) != ok {
			t.Errorf("checkListen(%q) = %v", address, err)
		}
	}
}

func TestLocalOnly(t *testing.T) {
	ts := newTestServer(t)
	for _, tc := range []struct {
		name, method, host, contentType, origin string
		want                                    int
	}{
		{"loopback", http.MethodGet, "127.0.0.1:8088", "", "", http.StatusOK},
		{"localhost", http.MethodGet, "localhost:8088", "", "", http.StatusOK},
		{"rebound name", http.MethodGet, "attacker.example:8088", "", "", http.StatusForbidden},
		{"form post", http.MethodPost, "127.0.0.1:8088", "text/plain", "", http.StatusUnsupportedMediaType},
		{"other origin", http.MethodPost, "127.0.0.1:8088", "application/json", "http://attacker.example", http.StatusForbidden},
	} {
		request := httptest.NewRequest(tc.method, "/api/settings/check", strings.NewReader(`{"limitBytes":1,"rules":[]}`))
		if tc.method == http.MethodGet {
			request = httptest.NewRequest(tc.method, "/api/live", nil)
		}
		request.Host = tc.host
		if tc.contentType != "" {
			request.Header.Set("Content-Type", tc.contentType)
		}
		if tc.origin != "" {
			request.Header.Set("Origin", tc.origin)
		}
		recorder := httptest.NewRecorder()
		ts.handler.ServeHTTP(recorder, request)
		if recorder.Code != tc.want {
			t.Errorf("%s: %d, want %d", tc.name, recorder.Code, tc.want)
		}
	}
}

func TestStaticPages(t *testing.T) {
	ts := newTestServer(t)
	for path, want := range map[string]string{"/": "UMC Demo Console", "/app.js": "/api/live", "/style.css": "--series-1"} {
		code, body := ts.do(t, http.MethodGet, path, nil)
		if code != http.StatusOK || !strings.Contains(string(body), want) {
			t.Errorf("GET %s: %d, missing %q", path, code, want)
		}
	}
	if code, _ := ts.do(t, http.MethodGet, "/private/pcf.log", nil); code != http.StatusNotFound {
		t.Errorf("GET /private/pcf.log: %d", code)
	}
}

func TestGetSettings(t *testing.T) {
	ts := newTestServer(t)
	code, body := ts.do(t, http.MethodGet, "/api/settings", nil)
	if code != http.StatusOK {
		t.Fatalf("%d %s", code, body)
	}
	got := decode[settingsResponse](t, body)
	if got.Path != ts.pcfcfg || got.LimitBytes != 52428800 || got.Running || got.Error != "" {
		t.Errorf("settings %+v", got)
	}
	if got.Source == nil || got.Source.Label != "throttlingProfiles[0] (internet, 1/010203)" {
		t.Errorf("source %+v", got.Source)
	}
	if want := []ruleJSON{{50, "10 Mbps", "10 Mbps"}, {0, "1 Mbps", "1 Mbps"}}; len(got.Rules) != 2 || got.Rules[0] != want[0] || got.Rules[1] != want[1] {
		t.Errorf("rules %+v", got.Rules)
	}
	check := got.Check
	if len(check.Errors) != 0 || len(check.Warnings) != 0 || len(check.Steps) != 2 {
		t.Fatalf("check %+v", check)
	}
	// 26214400 bytes at 20 Mbps, then 26214400 bytes at 10 Mbps.
	for i, want := range []float64{10.48576, 31.45728} {
		if s := check.Steps[i].Seconds; s == nil || math.Abs(*s-want) > 1e-6 {
			t.Errorf("step %d at %v s, want %v", i, s, want)
		}
	}
	if check.Steps[0].Label != "mid" || check.Steps[0].Bytes != 26214400 || check.Steps[1].Label != "low" || check.Steps[1].Bytes != 0 {
		t.Errorf("steps %+v", check.Steps)
	}
	want := "SEED_FIXTURE=1 LIMIT_BYTES=52428800 bash /repo/measurements/demo.sh " + ts.CoreDir + " /opt/free-ran-ue /opt/gtp5g-tunnel free5gc " + ts.runs
	if got.Command != want {
		t.Errorf("command %q, want %q", got.Command, want)
	}
}

func TestCommandQuoting(t *testing.T) {
	s := &server{DemoScript: "/home/me/my repo/measurements/demo.sh", CoreDir: "/tmp/core's"}
	want := `SEED_FIXTURE=1 LIMIT_BYTES=1048576 bash '/home/me/my repo/measurements/demo.sh' '/tmp/core'\''s' "$RAN_DIR" "$GTP5G_TUNNEL" "$SOURCE_NS" "$RUNS_DIR"`
	if got := s.command(1048576); got != want {
		t.Errorf("command\n%s\nwant\n%s", got, want)
	}
}

func checkRequest(limit int64, rules ...ruleJSON) settingsRequest {
	return settingsRequest{LimitBytes: limit, Rules: rules}
}

func TestCheckSettings(t *testing.T) {
	ts := newTestServer(t)
	for _, tc := range []struct {
		name     string
		request  settingsRequest
		errors   []string
		warnings []string
	}{
		{"defaults", checkRequest(52428800, ruleJSON{50, "10 Mbps", "10 Mbps"}, ruleJSON{0, "1 Mbps", "1 Mbps"}), nil, nil},
		{"first step at 8 Mbps", checkRequest(52428800, ruleJSON{50, "8 Mbps", "8 Mbps"}, ruleJSON{0, "1 Mbps", "1 Mbps"}), nil, nil},
		{"three rules", checkRequest(52428800, ruleJSON{50, "10 Mbps", "10 Mbps"}, ruleJSON{25, "5 Mbps", "5 Mbps"}, ruleJSON{0, "1 Mbps", "1 Mbps"}), nil, nil},
		{"three rules too slow", checkRequest(52428800, ruleJSON{60, "8 Mbps", "8 Mbps"}, ruleJSON{30, "4 Mbps", "4 Mbps"}, ruleJSON{0, "1 Mbps", "1 Mbps"}), nil, []string{"at about 56 s"}},
		{"limit", checkRequest(0, ruleJSON{50, "10 Mbps", "10 Mbps"}), []string{"The quota must be"}, nil},
		{"repeated percentage", checkRequest(52428800, ruleJSON{50, "10 Mbps", "10 Mbps"}, ruleJSON{50, "1 Mbps", "1 Mbps"}), []string{"The PCF rejects the configuration", "repeated"}, nil},
		{"format", checkRequest(52428800, ruleJSON{50, "10Mbps", "10 Mbps"}), []string{"The PCF rejects the configuration", "is not a bit rate"}, nil},
		{"not encodable", checkRequest(52428800, ruleJSON{50, "125001 bps", "10 Mbps"}), []string{"The SMF cannot encode"}, nil},
		{"no change", checkRequest(52428800, ruleJSON{100, "5 Mbps", "5 Mbps"}, ruleJSON{0, "5 Mbps", "5 Mbps"}), []string{"No rule changes the rate"}, nil},
		{"first step not below iperf", checkRequest(52428800, ruleJSON{50, "25 Mbps", "25 Mbps"}, ruleJSON{0, "1 Mbps", "1 Mbps"}), nil, []string{"is not below 20 Mbps"}},
		{"last step too late", checkRequest(52428800, ruleJSON{50, "2 Mbps", "2 Mbps"}, ruleJSON{0, "1 Mbps", "1 Mbps"}), nil, []string{"at about 115 s", "TRAFFIC_SECONDS=0"}},
		{"never reached", checkRequest(52428800, ruleJSON{50, "0 Kbps", "0 Kbps"}, ruleJSON{0, "1 Mbps", "1 Mbps"}), nil, []string{"will never happen", "usage stops growing"}},
		{"slow from the start", checkRequest(10485760, ruleJSON{100, "1 Mbps", "1 Mbps"}, ruleJSON{0, "500 Kbps", "500 Kbps"}), nil, []string{"at about 84 s"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, body := ts.do(t, http.MethodPost, "/api/settings/check", tc.request)
			if code != http.StatusOK {
				t.Fatalf("%d %s", code, body)
			}
			got := decode[checkResult](t, body)
			matches := func(kind string, messages, want []string) {
				if len(want) == 0 && len(messages) != 0 {
					t.Errorf("%s %q, want none", kind, messages)
				}
				joined := strings.Join(messages, "\n")
				for _, w := range want {
					if !strings.Contains(joined, w) {
						t.Errorf("%s %q, want one with %q", kind, messages, w)
					}
				}
			}
			matches("errors", got.Errors, tc.errors)
			matches("warnings", got.Warnings, tc.warnings)
		})
	}
}

func TestSaveSettings(t *testing.T) {
	ts := newTestServer(t)
	original, err := os.ReadFile(ts.pcfcfg)
	if err != nil {
		t.Fatal(err)
	}
	request := checkRequest(41943040, ruleJSON{0, "1 Mbps", "1 Mbps"}, ruleJSON{70, "8 Mbps", "8 Mbps"}, ruleJSON{35, "4 Mbps", "2 Mbps"})
	code, body := ts.do(t, http.MethodPost, "/api/settings", request)
	if code != http.StatusOK {
		t.Fatalf("%d %s", code, body)
	}
	saved := decode[saveResponse](t, body)
	if !saved.Saved || saved.Backup != "pcfcfg.yaml.bak.20261209-103000" || !strings.Contains(saved.Command, "LIMIT_BYTES=41943040 ") {
		t.Errorf("save %+v", saved)
	}
	backup, err := os.ReadFile(filepath.Join(filepath.Dir(ts.pcfcfg), saved.Backup))
	if err != nil || !bytes.Equal(backup, original) {
		t.Errorf("backup differs from the original: %v", err)
	}
	updated, err := os.ReadFile(ts.pcfcfg)
	if err != nil {
		t.Fatal(err)
	}
	lines, start, end, err := usageMonitoringBlock(original)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(updated), strings.Join(lines[:start], "")) || !strings.HasSuffix(string(updated), strings.Join(lines[end:], "")) {
		t.Errorf("content outside usageMonitoring changed:\n%s", updated)
	}
	out, err := expectOutput(t, ts.pcfcfg)
	if err != nil || out != "step1 8000 8000\nstep2 4000 2000\nstep3 1000 1000\n" {
		t.Errorf("expect on the saved file: %q, %v", out, err)
	}

	code, body = ts.do(t, http.MethodGet, "/api/settings", nil)
	got := decode[settingsResponse](t, body)
	if code != http.StatusOK || got.LimitBytes != 41943040 || len(got.Rules) != 3 || got.Rules[0] != (ruleJSON{70, "8 Mbps", "8 Mbps"}) {
		t.Errorf("settings after saving: %+v", got)
	}

	// A second save in the same second keeps the first backup.
	if code, body = ts.do(t, http.MethodPost, "/api/settings", checkRequest(52428800, ruleJSON{50, "10 Mbps", "10 Mbps"}, ruleJSON{0, "1 Mbps", "1 Mbps"})); code != http.StatusOK {
		t.Fatalf("%d %s", code, body)
	}
	if saved = decode[saveResponse](t, body); saved.Backup != "pcfcfg.yaml.bak.20261209-103000.1" {
		t.Errorf("second backup %q", saved.Backup)
	}
	if restored, _ := os.ReadFile(ts.pcfcfg); !bytes.Equal(restored, original) {
		t.Error("saving the original rules again did not give back the original file")
	}
}

func TestSaveSettingsRefused(t *testing.T) {
	ts := newTestServer(t)
	original, err := os.ReadFile(ts.pcfcfg)
	if err != nil {
		t.Fatal(err)
	}
	unchanged := func() {
		t.Helper()
		content, _ := os.ReadFile(ts.pcfcfg)
		entries, _ := os.ReadDir(filepath.Dir(ts.pcfcfg))
		if !bytes.Equal(content, original) || len(entries) != 1 {
			t.Errorf("pcfcfg.yaml changed or backed up: %d files", len(entries))
		}
	}

	code, body := ts.do(t, http.MethodPost, "/api/settings", checkRequest(52428800, ruleJSON{50, "125001 bps", "1 Mbps"}))
	if code != http.StatusUnprocessableEntity || !strings.Contains(string(body), "The SMF cannot encode") {
		t.Errorf("invalid rules: %d %s", code, body)
	}
	unchanged()

	touch(t, filepath.Join(ts.netns, "umc-Zz9Yy8Xx-core"))
	code, body = ts.do(t, http.MethodPost, "/api/settings", checkRequest(52428800, ruleJSON{50, "8 Mbps", "8 Mbps"}))
	if code != http.StatusConflict || decode[saveResponse](t, body).Check != nil {
		t.Errorf("while a demo runs: %d %s", code, body)
	}
	unchanged()
	if _, body = ts.do(t, http.MethodGet, "/api/settings", nil); !decode[settingsResponse](t, body).Running {
		t.Error("settings do not report the running demo")
	}

	ts.CoreDir = ""
	code, body = ts.do(t, http.MethodGet, "/api/settings", nil)
	if got := decode[settingsResponse](t, body); code != http.StatusOK || !strings.Contains(got.Error, "--core-dir") ||
		!strings.Contains(got.Command, `"$CORE_DIR"`) {
		t.Errorf("without --core-dir: %+v", got)
	}
}

func TestLiveAPI(t *testing.T) {
	ts := newTestServer(t)
	code, body := ts.do(t, http.MethodGet, "/api/live", nil)
	if live := decode[Live](t, body); code != http.StatusOK || live.Status != statusNone {
		t.Errorf("without a run: %d %s", code, body)
	}

	demoRun(t, ts.runs, "run.AbCd1234")
	touch(t, filepath.Join(ts.netns, "umc-AbCd1234-core"))
	ts.Collector.CollectFast(context.Background())
	ts.clock.t = ts.clock.t.Add(time.Second)
	ts.Collector.CollectFast(context.Background())
	ts.Collector.CollectStore(context.Background())
	code, body = ts.do(t, http.MethodGet, "/api/live", nil)
	live := decode[Live](t, body)
	if code != http.StatusOK || live.Status != statusRunning || *live.Remaining != 0 || *live.Limit != 52428800 ||
		len(live.Throughput) != 1 || live.Throughput[0].Mbps != 20 || len(live.QERUpdates) != 2 ||
		live.AMBR.Rows[directionDL] != stateOK || len(live.Thresholds) != 2 {
		t.Errorf("live %s", body)
	}
}
