package main

import (
	"bufio"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const evidenceDir = "../evidence/validation/live"

// evidenceLogs splits policy.log and terminal.log of the recorded run, whose lines start with
// "pcf.log:", "smf.log:", "ue.log:" or "gnb.log:", by source.
func evidenceLogs(t *testing.T) map[string][]string {
	t.Helper()
	logs := map[string][]string{}
	for _, name := range []string{"policy.log", "terminal.log"} {
		file, err := os.Open(filepath.Join(evidenceDir, name))
		if err != nil {
			t.Fatal(err)
		}
		scanner := bufio.NewScanner(file)
		for scanner.Scan() {
			source, line, ok := strings.Cut(scanner.Text(), ".log:")
			if !ok {
				t.Fatalf("%s: unexpected line %q", name, scanner.Text())
			}
			logs[source] = append(logs[source], line)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return logs
}

// The simulator of the recorded run logged in UTC.
func simulatorInUTC(t *testing.T) {
	t.Helper()
	saved := simulatorLocation
	simulatorLocation = time.UTC
	t.Cleanup(func() { simulatorLocation = saved })
}

func parseEvidence(t *testing.T) runLogs {
	t.Helper()
	simulatorInUTC(t)
	var logs runLogs
	for source, lines := range evidenceLogs(t) {
		for _, line := range lines {
			logs.add(source, line)
		}
	}
	return logs
}

func at(t *testing.T, stamp string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

func TestParseEvidenceLogs(t *testing.T) {
	logs := parseEvidence(t)

	wantPCF := []ambrEvent{
		{Time: at(t, "2026-12-07T14:19:50.131634190Z"), ULBps: 10e6, DLBps: 10e6, Text: "UL 10 Mbps DL 10 Mbps"},
		{Time: at(t, "2026-12-07T14:20:09.897967870Z"), ULBps: 1e6, DLBps: 1e6, Text: "UL 1 Mbps DL 1 Mbps"},
	}
	if !reflect.DeepEqual(logs.PCFThrottles, wantPCF) {
		t.Errorf("PCF throttles %+v, want %+v", logs.PCFThrottles, wantPCF)
	}
	wantQER := []ambrEvent{
		{Time: at(t, "2026-12-07T14:19:50.131988939Z"), ULBps: 10e6, DLBps: 10e6, Text: "UL 10 Mbps DL 10 Mbps"},
		{Time: at(t, "2026-12-07T14:20:09.898422840Z"), ULBps: 1e6, DLBps: 1e6, Text: "UL 1 Mbps DL 1 Mbps"},
	}
	if !reflect.DeepEqual(logs.QERUpdates, wantQER) {
		t.Errorf("QER updates %+v, want %+v", logs.QERUpdates, wantQER)
	}
	wantURR := []thresholdEvent{
		{Time: at(t, "2026-12-07T14:19:38.877549003Z"), Bytes: 26214400},
		{Time: at(t, "2026-12-07T14:19:50.131975349Z"), Bytes: 26213592},
		{Time: at(t, "2026-12-07T14:20:09.898361080Z"), Bytes: 0},
	}
	if !reflect.DeepEqual(logs.URR, wantURR) {
		t.Errorf("URR thresholds %+v, want %+v", logs.URR, wantURR)
	}
	wantUsage := []usageEvent{
		{Time: at(t, "2026-12-07T14:19:38.864478454Z"), Remaining: 52428800, Limit: 52428800},
		{Time: at(t, "2026-12-07T14:19:50.128814472Z"), Remaining: 26213592, Limit: 52428800},
		{Time: at(t, "2026-12-07T14:19:50.131634190Z"), Remaining: 26213592, Limit: 52428800},
		{Time: at(t, "2026-12-07T14:20:09.895469002Z"), Remaining: 0, Limit: 52428800},
		{Time: at(t, "2026-12-07T14:20:09.897967870Z"), Remaining: 0, Limit: 52428800},
	}
	if !reflect.DeepEqual(logs.Usage, wantUsage) {
		t.Errorf("usage %+v, want %+v", logs.Usage, wantUsage)
	}

	type rate struct {
		at      string
		ul, dl  int64
		initial bool
	}
	simplify := func(events []ambrEvent) []rate {
		var rates []rate
		for _, e := range events {
			rates = append(rates, rate{e.Time.UTC().Format(time.RFC3339), e.ULBps, e.DLBps, e.Initial})
		}
		return rates
	}
	wantUE := []rate{
		{"2026-12-07T14:19:38Z", 200e6, 100e6, true},
		{"2026-12-07T14:19:50Z", 10e6, 10e6, false},
		{"2026-12-07T14:20:09Z", 1e6, 1e6, false},
	}
	if got := simplify(logs.UEAMBR); !reflect.DeepEqual(got, wantUE) {
		t.Errorf("UE %+v, want %+v", got, wantUE)
	}
	wantGNB := []rate{{"2026-12-07T14:19:50Z", 10e6, 10e6, false}, {"2026-12-07T14:20:09Z", 1e6, 1e6, false}}
	if got := simplify(logs.GNBAMBR); !reflect.DeepEqual(got, wantGNB) {
		t.Errorf("gNB %+v, want %+v", got, wantGNB)
	}
}

func TestParseEvidenceQER(t *testing.T) {
	for name, want := range map[string]kbps{"before": {200000, 100000}, "mid": {10000, 10000}, "low": {1000, 1000}} {
		out, err := os.ReadFile(filepath.Join(evidenceDir, "qer-"+name+".json"))
		if err != nil {
			t.Fatal(err)
		}
		got, err := parseSessionAMBRQER(out)
		if err != nil || got == nil || *got != want {
			t.Errorf("qer-%s.json: %+v, %v; want %+v", name, got, err, want)
		}
	}
	if got, err := parseSessionAMBRQER([]byte("[]\n")); got != nil || err != nil {
		t.Errorf("no QER: %+v, %v", got, err)
	}
	if _, err := parseSessionAMBRQER([]byte("gtp5g-tunnel: error")); err == nil {
		t.Error("accepted a non-JSON output")
	}
}

func TestNASUnits(t *testing.T) {
	for unit, want := range map[string]int64{"1K": 1e3, "4K": 4e3, "256K": 256e3, "1M": 1e6, "16M": 16e6, "1G": 1e9, "64T": 64e12, "256P": 256e15} {
		if got := nasUnitBps[unit]; got != want {
			t.Errorf("%s = %d bps, want %d", unit, got, want)
		}
	}
	if len(nasUnitBps) != 25 {
		t.Errorf("%d units", len(nasUnitBps))
	}
	var logs runLogs
	logs.add("ue", "2026/12/07 14:19:38 \x1b[36m[INFO]\x1b[0m PDU session AMBR updated: SessAMBR[UL:3*16K,DL:2*4M]")
	if len(logs.UEAMBR) != 1 || logs.UEAMBR[0].ULBps != 48000 || logs.UEAMBR[0].DLBps != 8e6 {
		t.Errorf("UE %+v", logs.UEAMBR)
	}
}

func TestLogTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pcf.log")
	tail := &logTail{path: path}
	if lines, err := tail.lines(); lines != nil || err != nil {
		t.Fatalf("missing file: %q, %v", lines, err)
	}
	write := func(flag int, text string) {
		file, err := os.OpenFile(path, flag|os.O_WRONLY|os.O_CREATE, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.WriteString(text); err != nil {
			t.Fatal(err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want ...string) {
		t.Helper()
		lines, err := tail.lines()
		if err != nil || !reflect.DeepEqual(lines, want) {
			t.Errorf("lines = %q, %v; want %q", lines, err, want)
		}
	}
	write(os.O_APPEND, "one\ntw")
	check("one")
	check()
	write(os.O_APPEND, "o\nthree\n")
	check("two", "three")
	write(os.O_TRUNC, "new\n")
	check("new")
}
