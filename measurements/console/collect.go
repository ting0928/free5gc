package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/free5gc/pcf/pkg/factory"
)

// Live data of the latest demo run, read only. The console runs three external commands, always
// through Runner with an argument list (no shell), on namespaces checked against namespacePattern:
// mongosh and gtp5g-tunnel in the core namespace, and ip for the UE's tunnel counters.

// Runner runs an external command and returns its standard output.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

type execRunner struct{}

func (execRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			err = fmt.Errorf("%w: %s", err, lastLine(msg))
		}
		return nil, err
	}
	return out, nil
}

func lastLine(s string) string {
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		return s[i+1:]
	}
	return s
}

var namespacePattern = regexp.MustCompile(`^umc-[A-Za-z0-9]{8}-(core|ue)$`)

// mongoScript prints the usage limit of the demo subscription and its remaining allowed usage
// as stored by the PCF. As the PCF reads it (NFs/pcf/internal/sbi/processor/usage_monitoring.go),
// the remaining usage is the full limit (null here) only without allowedUsage; a totalVolume left
// out is 0, which the PCF stores without the field once the allowed usage is exhausted.
const mongoScript = `const s=db.getCollection("policyData.ues.smData").findOne({ueId:"` + demoSupi + `"});
const u=db.getCollection("policyData.ues.smData.usageMonData").findOne({ueId:"` + demoSupi + `",limitId:"` + demoLimitID + `"});
const l=s?.umDataLimits?.["` + demoLimitID + `"]?.usageLimit?.totalVolume, a=u?.allowedUsage;
print(JSON.stringify({limit:l==null?null:Number(l),remaining:a==null?null:Number(a.totalVolume??0)}));`

func checkNamespace(name string) error {
	if !namespacePattern.MatchString(name) {
		return fmt.Errorf("unexpected namespace name %q", name)
	}
	return nil
}

const (
	commandTimeout = 3 * time.Second
	maxThroughput  = 3600 // samples kept, one a second: the last hour of a run
	updatingWindow = 5 * time.Second
	statusNone     = "none"
	statusRunning  = "running"
	statusDone     = "done"
	statusEnded    = "ended"
	remainingMongo = "mongo"
	remainingLog   = "log"
	directionUL    = "ul"
	directionDL    = "dl"
	stateOK        = "ok"
	stateUpdating  = "updating"
	stateMismatch  = "mismatch"
	stateWaiting   = "waiting"
	sourceDefault  = "default"
	sourceNotUsed  = "none"
)

var (
	logSources     = []string{"pcf", "smf", "ue", "gnb"}
	commandSources = []string{"gtp5g-tunnel", "ip", "mongosh"}
)

// Collector polls the latest run under RunsDir.
type Collector struct {
	RunsDir     string
	GTP5GTunnel string
	NetnsDir    string // /run/netns
	Runner      Runner
	Now         func() time.Time

	mu    sync.Mutex
	state *runState
}

type rxSample struct {
	at    time.Time
	bytes uint64
}

type kbps struct {
	UL int64 `json:"ul"`
	DL int64 `json:"dl"`
}

type runState struct {
	name   string
	dir    string
	suffix string
	status string

	rules       []factory.ThrottlingRule
	rulesLabel  string
	rulesLoaded bool
	rulesErr    string

	tails map[string]*logTail
	logs  runLogs

	limit, remaining *int64
	thresholds       []boundary

	qer        *kbps
	qerChanged time.Time

	lastRx     *rxSample
	throughput []throughputPoint
	// Unix milliseconds of the run's first sample, kept when old samples are dropped.
	throughputStart int64

	errors map[string]string
}

type throughputPoint struct {
	T    int64   `json:"t"` // Unix milliseconds
	Mbps float64 `json:"mbps"`
}

func (c *Collector) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Collector) netnsDir() string {
	if c.NetnsDir != "" {
		return c.NetnsDir
	}
	return "/run/netns"
}

// latestRun returns the most recently modified run.* directory, "" if none.
func latestRun(runsDir string) (string, error) {
	if runsDir == "" {
		return "", nil
	}
	entries, err := os.ReadDir(runsDir)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	var latest string
	var latestTime time.Time
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "run.") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if latest == "" || info.ModTime().After(latestTime) {
			latest, latestTime = entry.Name(), info.ModTime()
		}
	}
	return latest, nil
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// anyDemoRunning reports whether the namespaces of any demo run exist, in or out of RunsDir.
func (c *Collector) anyDemoRunning() bool {
	entries, err := os.ReadDir(c.netnsDir())
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if namespacePattern.MatchString(entry.Name()) && strings.HasSuffix(entry.Name(), "-core") {
			return true
		}
	}
	return false
}

// refresh switches to the latest run and updates its status. It returns the state to collect, nil
// when there is no run.
func (c *Collector) refresh() (*runState, error) {
	name, err := latestRun(c.RunsDir)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if name == "" {
		c.state = nil
		return nil, nil
	}
	if c.state == nil || c.state.name != name {
		dir := filepath.Join(c.RunsDir, name)
		state := &runState{name: name, dir: dir, suffix: strings.TrimPrefix(name, "run."),
			tails: map[string]*logTail{}, errors: map[string]string{}}
		for _, source := range logSources {
			state.tails[source] = &logTail{path: filepath.Join(dir, "private", source+".log")}
		}
		c.state = state
	}
	state := c.state
	switch {
	case exists(filepath.Join(c.netnsDir(), "umc-"+state.suffix+"-core")):
		state.status = statusRunning
	case exists(filepath.Join(state.dir, "regression.after")):
		state.status = statusDone
	default:
		state.status = statusEnded
	}
	if state.status != statusRunning {
		// The commands stop with the run: their last errors (often the run's own clean-up
		// terminating them) no longer say anything.
		for _, source := range commandSources {
			delete(state.errors, source)
		}
	}
	return state, nil
}

// CollectFast reads the logs, the UPF's QER and the UE's counters: every second.
func (c *Collector) CollectFast(ctx context.Context) {
	state, err := c.refresh()
	if err != nil || state == nil {
		return
	}
	c.loadRules(state)
	c.readLogs(state)

	c.mu.Lock()
	running := state.status == statusRunning
	c.mu.Unlock()
	if !running {
		return
	}
	core, ue := "umc-"+state.suffix+"-core", "umc-"+state.suffix+"-ue"
	if checkNamespace(core) != nil || checkNamespace(ue) != nil {
		c.setError(state, "namespace", fmt.Errorf("unexpected run name %q", state.name))
		return
	}
	if c.GTP5GTunnel == "" {
		c.setError(state, "gtp5g-tunnel", errors.New("--gtp5g-tunnel not given"))
	} else {
		out, err := c.run(ctx, "sudo", "-n", "ip", "netns", "exec", core, c.GTP5GTunnel, "list", "qer")
		var qer *kbps
		if err == nil {
			qer, err = parseSessionAMBRQER(out)
		}
		c.update(state, "gtp5g-tunnel", err, func() {
			if qer != nil && (state.qer == nil || *state.qer != *qer) {
				state.qer, state.qerChanged = qer, c.now()
			}
		})
	}
	out, err := c.run(ctx, "sudo", "-n", "ip", "-n", ue, "-s", "-j", "link", "show", "dev", "ueTun0")
	var rx uint64
	if err == nil {
		rx, err = parseRxBytes(out)
	}
	at := c.now()
	c.update(state, "ip", err, func() { state.addRx(at, rx) })
}

// CollectStore reads the usage limit and the remaining allowed usage from the run's MongoDB:
// every 2 seconds.
func (c *Collector) CollectStore(ctx context.Context) {
	c.mu.Lock()
	state := c.state
	running := state != nil && state.status == statusRunning
	c.mu.Unlock()
	if !running {
		return
	}
	core := "umc-" + state.suffix + "-core"
	if err := checkNamespace(core); err != nil {
		return
	}
	out, err := c.run(ctx, "sudo", "-n", "ip", "netns", "exec", core, "mongosh", "free5gc", "--quiet", "--eval", mongoScript)
	var stored struct{ Limit, Remaining *int64 }
	if err == nil {
		err = parseLastJSONLine(out, &stored)
	}
	c.update(state, "mongosh", err, func() {
		if stored.Limit != nil {
			state.limit = stored.Limit
			state.remaining = stored.Remaining
			if state.remaining == nil {
				// The PCF also takes a missing remaining allowed usage as the full limit.
				state.remaining = stored.Limit
			}
		}
	})
}

func (c *Collector) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	return c.Runner.Run(ctx, name, args...)
}

// update applies apply to state under the lock, unless the run changed meanwhile, and records err.
func (c *Collector) update(state *runState, source string, err error, apply func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state != state {
		return
	}
	if err != nil {
		state.errors[source] = err.Error()
		return
	}
	delete(state.errors, source)
	apply()
}

func (c *Collector) setError(state *runState, source string, err error) {
	c.update(state, source, err, func() {})
}

// loadRules reads the throttling rules from the run's copy of pcfcfg.yaml, once.
func (c *Collector) loadRules(state *runState) {
	c.mu.Lock()
	loaded := state.rulesLoaded
	c.mu.Unlock()
	if loaded {
		return
	}
	path := filepath.Join(state.dir, "private", "config", "pcfcfg.yaml")
	if !exists(path) {
		return
	}
	content, err := os.ReadFile(path)
	var cfg *factory.Config
	if err == nil {
		cfg, err = parsePCFConfig(content)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	state.rulesLoaded = true
	if err != nil {
		state.rulesErr = err.Error()
		return
	}
	state.rules, state.rulesLabel = appliedRulesLabel(cfg)
}

func appliedRulesLabel(cfg *factory.Config) ([]factory.ThrottlingRule, string) {
	rules, source := appliedRules(cfg, demoDnn, demoSnssai())
	return rules, source.Label
}

func (c *Collector) readLogs(state *runState) {
	for _, source := range logSources {
		lines, err := state.tails[source].lines()
		c.update(state, source+".log", err, func() {
			for _, line := range lines {
				state.logs.add(source, line)
			}
		})
	}
}

func (s *runState) addRx(at time.Time, rx uint64) {
	if last := s.lastRx; last != nil && rx >= last.bytes && at.After(last.at) {
		mbps := float64(rx-last.bytes) * 8 / at.Sub(last.at).Seconds() / 1e6
		s.throughput = append(s.throughput, throughputPoint{T: at.UnixMilli(), Mbps: mbps})
		if s.throughputStart == 0 {
			s.throughputStart = at.UnixMilli()
		}
		if len(s.throughput) > maxThroughput {
			s.throughput = s.throughput[len(s.throughput)-maxThroughput:]
		}
	}
	s.lastRx = &rxSample{at: at, bytes: rx}
}

// parseSessionAMBRQER returns the MBR of the Session-AMBR QER from "gtp5g-tunnel list qer": the
// QER of QFI 0 applied to PDRs. nil if there is none yet.
func parseSessionAMBRQER(out []byte) (*kbps, error) {
	var qers []struct {
		QFI    int
		PDRIDs []int
		MBR    struct {
			UL int64 `json:"UL_Kbps"`
			DL int64 `json:"DL_Kbps"`
		}
	}
	if err := json.Unmarshal(bytes.TrimSpace(out), &qers); err != nil {
		return nil, fmt.Errorf("gtp5g-tunnel output: %w", err)
	}
	for _, qer := range qers {
		if qer.QFI == 0 && len(qer.PDRIDs) > 0 {
			return &kbps{UL: qer.MBR.UL, DL: qer.MBR.DL}, nil
		}
	}
	return nil, nil
}

// parseRxBytes returns the received bytes of "ip -s -j link show dev ueTun0".
func parseRxBytes(out []byte) (uint64, error) {
	var links []struct {
		Stats64 *struct {
			RX struct {
				Bytes uint64 `json:"bytes"`
			} `json:"rx"`
		} `json:"stats64"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out), &links); err != nil {
		return 0, fmt.Errorf("ip output: %w", err)
	}
	if len(links) != 1 || links[0].Stats64 == nil {
		return 0, errors.New("ip output: no stats64 of ueTun0")
	}
	return links[0].Stats64.RX.Bytes, nil
}

// parseLastJSONLine decodes the last line of out that holds a JSON object: mongosh may print
// warnings before it.
func parseLastJSONLine(out []byte, v any) error {
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if line := strings.TrimSpace(lines[i]); strings.HasPrefix(line, "{") {
			return json.Unmarshal([]byte(line), v)
		}
	}
	return errors.New("mongosh output: no JSON object")
}

// Live is the /api/live response.
type Live struct {
	Status          string            `json:"status"`
	Run             string            `json:"run,omitempty"`
	Now             int64             `json:"now"`
	Limit           *int64            `json:"limit"`
	Remaining       *int64            `json:"remaining"`
	RemainingSource string            `json:"remainingSource,omitempty"`
	RulesSource     string            `json:"rulesSource,omitempty"`
	Thresholds      []boundary        `json:"thresholds"`
	URRThreshold    *int64            `json:"urrThreshold"`
	AMBR            ambrTable         `json:"ambr"`
	Throughput      []throughputPoint `json:"throughput"`
	// Unix milliseconds of the run's first throughput sample: the chart's 0 s, also once the
	// samples of a run longer than an hour start to be dropped.
	ThroughputStart int64       `json:"throughputStart,omitempty"`
	QERUpdates      []qerUpdate `json:"qerUpdates"`
	Errors          []string    `json:"errors"`
}

type qerUpdate struct {
	T    int64  `json:"t"`
	UL   int64  `json:"ul"` // kbps
	DL   int64  `json:"dl"`
	Text string `json:"text"`
}

type ambrColumn struct {
	Key string `json:"key"`
	// Value in kbps, nil if not known yet.
	Value *kbps `json:"value"`
	// Source: "default" (subscription's Session-AMBR, not compared), "none" (no update yet, not
	// compared), "" (compared).
	Source string `json:"source,omitempty"`
}

type ambrTable struct {
	Columns []ambrColumn `json:"columns"`
	// State of each row (ul, dl): ok, updating, mismatch or waiting (fewer than two values).
	Rows       map[string]string `json:"rows"`
	Throttled  bool              `json:"throttled"`
	LastChange int64             `json:"lastChange,omitempty"`
}

// Snapshot returns the live data of the latest run.
func (c *Collector) Snapshot() Live {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	live := Live{Status: statusNone, Now: now.UnixMilli(), Thresholds: []boundary{},
		Throughput: []throughputPoint{}, QERUpdates: []qerUpdate{}, Errors: []string{}}
	s := c.state
	if s == nil {
		live.AMBR = buildAMBRTable(nil, now)
		return live
	}
	live.Status, live.Run, live.RulesSource = s.status, s.name, s.rulesLabel

	// The usage limit and remaining allowed usage: MongoDB, else what the PCF logged last.
	live.Limit, live.Remaining = s.limit, s.remaining
	if s.limit != nil {
		live.RemainingSource = remainingMongo
	} else if n := len(s.logs.Usage); n > 0 {
		last := s.logs.Usage[n-1]
		live.Limit, live.Remaining, live.RemainingSource = &last.Limit, &last.Remaining, remainingLog
	}
	if live.Limit != nil && s.rulesLoaded && s.rulesErr == "" {
		if s.thresholds == nil {
			s.thresholds = usageBoundaries(*live.Limit, s.rules)
		}
		live.Thresholds = s.thresholds
	}
	if n := len(s.logs.URR); n > 0 {
		live.URRThreshold = &s.logs.URR[n-1].Bytes
	}
	live.AMBR = buildAMBRTable(s, now)
	live.Throughput, live.ThroughputStart = append(live.Throughput, s.throughput...), s.throughputStart
	for _, e := range s.logs.QERUpdates {
		live.QERUpdates = append(live.QERUpdates, qerUpdate{
			T: e.Time.UnixMilli(), UL: e.ULBps / 1000, DL: e.DLBps / 1000, Text: e.Text,
		})
	}
	if s.rulesErr != "" {
		live.Errors = append(live.Errors, "pcfcfg.yaml: "+s.rulesErr)
	}
	sources := make([]string, 0, len(s.errors))
	for source := range s.errors {
		sources = append(sources, source)
	}
	sort.Strings(sources)
	for _, source := range sources {
		live.Errors = append(live.Errors, source+": "+s.errors[source])
	}
	return live
}

func lastAMBR(events []ambrEvent) *ambrEvent {
	if len(events) == 0 {
		return nil
	}
	return &events[len(events)-1]
}

func eventKbps(e *ambrEvent) *kbps {
	if e == nil {
		return nil
	}
	return &kbps{UL: e.ULBps / 1000, DL: e.DLBps / 1000}
}

// buildAMBRTable compares the Session-AMBR the PCF decided, the UPF enforces, and the gNB and the
// UE applied, in kbps. Before the first throttling the PCF and the gNB have nothing to compare.
// While the run goes on, a value still missing counts as different.
func buildAMBRTable(s *runState, now time.Time) ambrTable {
	table := ambrTable{Rows: map[string]string{directionUL: stateWaiting, directionDL: stateWaiting}}
	if s == nil {
		table.Columns = []ambrColumn{{Key: "pcf", Source: sourceDefault}, {Key: "qer"}, {Key: "gnb", Source: sourceNotUsed}, {Key: "ue"}}
		return table
	}
	pcf, smf, gnb, ue := lastAMBR(s.logs.PCFThrottles), lastAMBR(s.logs.QERUpdates), lastAMBR(s.logs.GNBAMBR), lastAMBR(s.logs.UEAMBR)
	table.Throttled = pcf != nil
	columns := []ambrColumn{{Key: "pcf", Value: eventKbps(pcf)}, {Key: "qer", Value: s.qer}, {Key: "gnb", Value: eventKbps(gnb)}, {Key: "ue", Value: eventKbps(ue)}}
	if !table.Throttled {
		columns[0].Source = sourceDefault
		columns[2].Source = sourceNotUsed
	}
	table.Columns = columns

	var last time.Time
	for _, e := range []*ambrEvent{pcf, smf, gnb, ue} {
		if e != nil && e.Time.After(last) {
			last = e.Time
		}
	}
	if s.qerChanged.After(last) {
		last = s.qerChanged
	}
	if !last.IsZero() {
		table.LastChange = last.UnixMilli()
	}

	for _, direction := range []string{directionUL, directionDL} {
		var values []int64
		missing := false
		for _, column := range columns {
			if column.Source != "" {
				continue
			}
			if column.Value == nil {
				missing = missing || s.status == statusRunning
				continue
			}
			if direction == directionUL {
				values = append(values, column.Value.UL)
			} else {
				values = append(values, column.Value.DL)
			}
		}
		switch {
		case len(values) == 0, len(values) == 1 && !missing:
			table.Rows[direction] = stateWaiting
		case !missing && allEqual(values):
			table.Rows[direction] = stateOK
		case now.Sub(last) < updatingWindow:
			table.Rows[direction] = stateUpdating
		default:
			table.Rows[direction] = stateMismatch
		}
	}
	return table
}

func allEqual(values []int64) bool {
	for _, v := range values[1:] {
		if v != values[0] {
			return false
		}
	}
	return true
}

// Start polls until ctx is done.
func (c *Collector) Start(ctx context.Context) {
	go every(ctx, time.Second, c.CollectFast)
	go every(ctx, 2*time.Second, c.CollectStore)
}

func every(ctx context.Context, period time.Duration, f func(context.Context)) {
	ticker := time.NewTicker(period)
	defer ticker.Stop()
	for {
		f(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
