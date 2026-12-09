package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeRunner answers the three commands of the collector with fixed outputs.
type fakeRunner struct {
	mu       sync.Mutex
	calls    [][]string
	qer      []byte
	rx       uint64
	mongo    string
	mongoErr error
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	call := append([]string{name}, args...)
	f.calls = append(f.calls, call)
	command := strings.Join(call, " ")
	switch {
	case strings.Contains(command, " mongosh "):
		if f.mongoErr != nil {
			return nil, f.mongoErr
		}
		return []byte("Warning: something\n" + f.mongo + "\n"), nil
	case strings.HasSuffix(command, " list qer"):
		return f.qer, nil
	case strings.Contains(command, " link show dev ueTun0"):
		f.rx += 2_500_000
		return fmt.Appendf(nil, `[{"ifname":"ueTun0","stats64":{"rx":{"bytes":%d,"packets":1},"tx":{"bytes":0}}}]`, f.rx), nil
	}
	return nil, fmt.Errorf("unexpected command %q", command)
}

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }

// demoRun lays out a run directory as demo.sh leaves it, with the recorded logs.
func demoRun(t *testing.T, runs, name string) string {
	t.Helper()
	dir := filepath.Join(runs, name)
	if err := os.MkdirAll(filepath.Join(dir, "private", "config"), 0o700); err != nil {
		t.Fatal(err)
	}
	for source, lines := range evidenceLogs(t) {
		content := strings.Join(lines, "\n") + "\n"
		if err := os.WriteFile(filepath.Join(dir, "private", source+".log"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "private", "config", "pcfcfg.yaml"), readRepoPCFConfig(t), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func newTestCollector(t *testing.T) (*Collector, *fakeRunner, *fakeClock, string, string) {
	t.Helper()
	simulatorInUTC(t)
	runs, netns := t.TempDir(), t.TempDir()
	qer, err := os.ReadFile(filepath.Join(evidenceDir, "qer-low.json"))
	if err != nil {
		t.Fatal(err)
	}
	runner := &fakeRunner{qer: qer, mongo: `{"limit":52428800,"remaining":0}`}
	clock := &fakeClock{t: at(t, "2026-12-07T14:21:00Z")}
	c := &Collector{RunsDir: runs, GTP5GTunnel: "/opt/gtp5g-tunnel", NetnsDir: netns, Runner: runner, Now: clock.now}
	return c, runner, clock, runs, netns
}

func touch(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCollectorWithoutRun(t *testing.T) {
	c, runner, _, _, _ := newTestCollector(t)
	c.CollectFast(context.Background())
	c.CollectStore(context.Background())
	live := c.Snapshot()
	if live.Status != statusNone || live.Run != "" || len(runner.calls) != 0 {
		t.Errorf("live %+v after %d commands", live, len(runner.calls))
	}
	c.RunsDir = filepath.Join(t.TempDir(), "missing")
	c.CollectFast(context.Background())
	if c.Snapshot().Status != statusNone {
		t.Error("a missing runs directory is not empty")
	}
}

func TestCollectorRunningDemo(t *testing.T) {
	c, runner, clock, runs, netns := newTestCollector(t)
	demoRun(t, runs, "run.AbCd1234")
	touch(t, filepath.Join(netns, "umc-AbCd1234-core"))
	ctx := context.Background()

	c.CollectFast(ctx)
	clock.t = clock.t.Add(time.Second)
	c.CollectFast(ctx)
	c.CollectStore(ctx)
	clock.t = clock.t.Add(2 * time.Second)
	c.CollectFast(ctx)

	wantCalls := [][]string{
		{"sudo", "-n", "ip", "netns", "exec", "umc-AbCd1234-core", "/opt/gtp5g-tunnel", "list", "qer"},
		{"sudo", "-n", "ip", "-n", "umc-AbCd1234-ue", "-s", "-j", "link", "show", "dev", "ueTun0"},
		{"sudo", "-n", "ip", "netns", "exec", "umc-AbCd1234-core", "/opt/gtp5g-tunnel", "list", "qer"},
		{"sudo", "-n", "ip", "-n", "umc-AbCd1234-ue", "-s", "-j", "link", "show", "dev", "ueTun0"},
		{"sudo", "-n", "ip", "netns", "exec", "umc-AbCd1234-core", "mongosh", "free5gc", "--quiet", "--eval", mongoScript},
	}
	if !reflect.DeepEqual(runner.calls[:5], wantCalls) {
		t.Errorf("commands\n%q\nwant\n%q", runner.calls[:5], wantCalls)
	}

	// The /api/live document.
	encoded, err := json.Marshal(c.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	var live map[string]any
	if err := json.Unmarshal(encoded, &live); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"status": "running", "run": "run.AbCd1234", "now": float64(at(t, "2026-12-07T14:21:03Z").UnixMilli()),
		"limit": float64(52428800), "remaining": float64(0), "remainingSource": "mongo",
		"rulesSource":  "throttlingProfiles[0] (internet, 1/010203)",
		"urrThreshold": float64(0),
		"thresholds": []any{
			map[string]any{"bytes": float64(26214400), "percent": float64(50), "uplink": "10 Mbps", "downlink": "10 Mbps"},
			map[string]any{"bytes": float64(0), "percent": float64(0), "uplink": "1 Mbps", "downlink": "1 Mbps"},
		},
		"ambr": map[string]any{
			"columns": []any{
				map[string]any{"key": "pcf", "value": map[string]any{"ul": float64(1000), "dl": float64(1000)}},
				map[string]any{"key": "qer", "value": map[string]any{"ul": float64(1000), "dl": float64(1000)}},
				map[string]any{"key": "gnb", "value": map[string]any{"ul": float64(1000), "dl": float64(1000)}},
				map[string]any{"key": "ue", "value": map[string]any{"ul": float64(1000), "dl": float64(1000)}},
			},
			"rows":       map[string]any{"ul": "ok", "dl": "ok"},
			"throttled":  true,
			"lastChange": float64(at(t, "2026-12-07T14:21:00Z").UnixMilli()),
		},
		"throughput": []any{
			map[string]any{"t": float64(at(t, "2026-12-07T14:21:01Z").UnixMilli()), "mbps": float64(20)},
			map[string]any{"t": float64(at(t, "2026-12-07T14:21:03Z").UnixMilli()), "mbps": float64(10)},
		},
		"throughputStart": float64(at(t, "2026-12-07T14:21:01Z").UnixMilli()),
		"qerUpdates": []any{
			map[string]any{"t": float64(at(t, "2026-12-07T14:19:50.131988939Z").UnixMilli()), "ul": float64(10000), "dl": float64(10000), "text": "UL 10 Mbps DL 10 Mbps"},
			map[string]any{"t": float64(at(t, "2026-12-07T14:20:09.898422840Z").UnixMilli()), "ul": float64(1000), "dl": float64(1000), "text": "UL 1 Mbps DL 1 Mbps"},
		},
		"errors": []any{},
	}
	if !reflect.DeepEqual(live, want) {
		got, _ := json.MarshalIndent(live, "", "  ")
		expected, _ := json.MarshalIndent(want, "", "  ")
		t.Errorf("live\n%s\nwant\n%s", got, expected)
	}
	if strings.Contains(string(encoded), "imsi-") || strings.Contains(string(encoded), "SM policy") {
		t.Errorf("live data leaks log content: %s", encoded)
	}
}

// A run that keeps its traffic going keeps the last hour of samples, and the time of its first.
func TestCollectorKeepsLastHour(t *testing.T) {
	var s runState
	start := at(t, "2026-12-07T14:20:00Z")
	for i := range maxThroughput + 11 {
		s.addRx(start.Add(time.Duration(i)*time.Second), uint64(i)*2_500_000)
	}
	if len(s.throughput) != maxThroughput {
		t.Fatalf("%d samples, want %d", len(s.throughput), maxThroughput)
	}
	if got, want := s.throughput[0].T, start.Add(11*time.Second).UnixMilli(); got != want {
		t.Errorf("first sample kept at %d, want %d", got, want)
	}
	if got, want := s.throughputStart, start.Add(time.Second).UnixMilli(); got != want {
		t.Errorf("throughputStart %d, want %d (the run's first sample)", got, want)
	}
	if mbps := s.throughput[len(s.throughput)-1].Mbps; mbps != 20 {
		t.Errorf("last sample %v Mbps, want 20", mbps)
	}
}

func TestCollectorAMBRStates(t *testing.T) {
	c, runner, clock, runs, netns := newTestCollector(t)
	demoRun(t, runs, "run.AbCd1234")
	touch(t, filepath.Join(netns, "umc-AbCd1234-core"))
	mid, err := os.ReadFile(filepath.Join(evidenceDir, "qer-mid.json"))
	if err != nil {
		t.Fatal(err)
	}
	runner.qer = mid // the UPF still at 10 Mbps while the others are at 1 Mbps

	clock.t = at(t, "2026-12-07T14:20:11Z")
	c.CollectFast(context.Background())
	if rows := c.Snapshot().AMBR.Rows; rows[directionUL] != stateUpdating || rows[directionDL] != stateUpdating {
		t.Errorf("rows %v within 5 s of the last change, want updating", rows)
	}
	clock.t = clock.t.Add(10 * time.Second)
	if rows := c.Snapshot().AMBR.Rows; rows[directionUL] != stateMismatch {
		t.Errorf("rows %v, want mismatch", rows)
	}

	// Before the first throttling: only the UPF and the UE are compared.
	logs := evidenceLogs(t)
	dir := filepath.Join(runs, "run.AbCd1234", "private")
	for source, lines := range map[string][]string{"pcf": logs["pcf"][:2], "smf": logs["smf"][:1], "ue": logs["ue"][:1], "gnb": nil} {
		if err := os.WriteFile(filepath.Join(dir, source+".log"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	runner.qer, err = os.ReadFile(filepath.Join(evidenceDir, "qer-before.json"))
	if err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.state = nil // start over: the logs were rewritten
	c.mu.Unlock()
	c.CollectFast(context.Background())
	table := c.Snapshot().AMBR
	if table.Throttled || table.Columns[0].Source != sourceDefault || table.Columns[2].Source != sourceNotUsed {
		t.Errorf("table %+v before throttling", table)
	}
	if table.Rows[directionUL] != stateOK || table.Rows[directionDL] != stateOK ||
		*table.Columns[1].Value != (kbps{200000, 100000}) || *table.Columns[3].Value != (kbps{200000, 100000}) {
		t.Errorf("table %+v, want the UPF and the UE at UL 200 DL 100 Mbps", table)
	}
}

func TestCollectorRunStatusAndSwitch(t *testing.T) {
	c, runner, clock, runs, netns := newTestCollector(t)
	old := demoRun(t, runs, "run.Old00000")
	touch(t, filepath.Join(old, "regression.after"))
	past := clock.t.Add(-time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	c.CollectFast(context.Background())
	c.CollectStore(context.Background())
	live := c.Snapshot()
	if live.Status != statusDone || live.Run != "run.Old00000" || len(runner.calls) != 0 {
		t.Errorf("finished run: %s %s after %d commands", live.Status, live.Run, len(runner.calls))
	}
	// Without MongoDB, the limit and the remaining allowed usage come from the PCF's log.
	if live.RemainingSource != remainingLog || *live.Limit != 52428800 || *live.Remaining != 0 || len(live.Thresholds) != 2 {
		t.Errorf("finished run: %+v", live)
	}

	// A newer run replaces the data of the former.
	dir := filepath.Join(runs, "run.New11111")
	if err := os.MkdirAll(filepath.Join(dir, "private"), 0o700); err != nil {
		t.Fatal(err)
	}
	touch(t, filepath.Join(netns, "umc-New11111-core"))
	runner.mongoErr = errors.New("exit status 1: sudo: a password is required")
	c.CollectFast(context.Background())
	c.CollectStore(context.Background())
	live = c.Snapshot()
	if live.Status != statusRunning || live.Run != "run.New11111" || live.Limit != nil ||
		len(live.QERUpdates) != 0 || len(live.Throughput) != 0 || len(live.Thresholds) != 0 {
		t.Errorf("new run: %+v", live)
	}
	if want := "mongosh: exit status 1: sudo: a password is required"; !reflect.DeepEqual(live.Errors, []string{want}) {
		t.Errorf("errors %q, want %q", live.Errors, want)
	}

	// The namespaces are gone, without regression.after: the run ended early. The commands'
	// errors go with it.
	if err := os.Remove(filepath.Join(netns, "umc-New11111-core")); err != nil {
		t.Fatal(err)
	}
	c.CollectFast(context.Background())
	if live = c.Snapshot(); live.Status != statusEnded || len(live.Errors) != 0 {
		t.Errorf("status %s, errors %q; want ended without errors", live.Status, live.Errors)
	}
}

func TestCollectorChecksNamespaces(t *testing.T) {
	c, runner, _, runs, netns := newTestCollector(t)
	if err := os.MkdirAll(filepath.Join(runs, "run.a-b;c"), 0o700); err != nil {
		t.Fatal(err)
	}
	touch(t, filepath.Join(netns, "umc-a-b;c-core"))
	c.CollectFast(context.Background())
	c.CollectStore(context.Background())
	if len(runner.calls) != 0 {
		t.Errorf("ran %q for a run with an unexpected name", runner.calls)
	}
	if c.anyDemoRunning() {
		t.Error("anyDemoRunning takes umc-a-b;c-core for a demo")
	}
	touch(t, filepath.Join(netns, "umc-Zz9Yy8Xx-core"))
	if !c.anyDemoRunning() {
		t.Error("anyDemoRunning ignores umc-Zz9Yy8Xx-core")
	}
}
