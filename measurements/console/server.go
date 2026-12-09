package main

import (
	"cmp"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v2"

	"github.com/free5gc/pcf/pkg/factory"
)

//go:embed web
var webFiles embed.FS

// The demo's traffic: demo.sh runs iperf3 at 20 Mbps, by default for 50 seconds.
const (
	defaultLimitBytes = 52428800
	maxLimitBytes     = 999999999999999 // 15 digits, as seed-quota.sh and demo.sh accept
	iperfBps          = 20_000_000
	lastStepDeadline  = 45 // seconds: demo.sh must see the last step before iperf3 ends by default
)

type server struct {
	CoreDir, RanDir, GTP5GTunnel, SourceNS, RunsDir string
	DemoScript                                      string
	Collector                                       *Collector
	Now                                             func() time.Time

	saveMu sync.Mutex
	limit  int64 // the last limit saved
}

func (s *server) pcfcfgPath() string {
	if s.CoreDir == "" {
		return ""
	}
	return filepath.Join(s.CoreDir, "config", "pcfcfg.yaml")
}

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	static, err := fs.Sub(webFiles, "web")
	if err != nil {
		panic(err)
	}
	mux.Handle("GET /", http.FileServer(http.FS(static)))
	mux.HandleFunc("GET /api/settings", s.getSettings)
	mux.HandleFunc("POST /api/settings/check", s.checkSettings)
	mux.HandleFunc("POST /api/settings", s.saveSettings)
	mux.HandleFunc("GET /api/live", s.getLive)
	return localOnly(mux)
}

// localOnly refuses requests whose Host is not a loopback name (DNS rebinding), and POSTs that are
// not JSON from this origin, which a page of another site could send.
func localOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host
		}
		if !isLoopbackHost(host) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		if r.Method == http.MethodPost {
			mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if mediaType != "application/json" {
				http.Error(w, "JSON only", http.StatusUnsupportedMediaType)
				return
			}
			if origin := r.Header.Get("Origin"); origin != "" && origin != "http://"+r.Host {
				http.Error(w, "forbidden origin", http.StatusForbidden)
				return
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
		next.ServeHTTP(w, r)
	})
}

func isLoopbackHost(host string) bool {
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// checkListen accepts loopback addresses only: the console rewrites the PCF configuration.
func checkListen(address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	if !isLoopbackHost(host) {
		return fmt.Errorf("--listen %s: only a loopback address (127.0.0.1, ::1, localhost) is allowed", address)
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

type ruleJSON struct {
	RemainingPercent int64  `json:"remainingPercent"`
	Uplink           string `json:"uplink"`
	Downlink         string `json:"downlink"`
}

type settingsRequest struct {
	LimitBytes int64      `json:"limitBytes"`
	Rules      []ruleJSON `json:"rules"`
}

type timedStep struct {
	step
	Bytes int64 `json:"bytes"` // remaining allowed usage when the step happens
	// Seconds since iperf3 started, estimated; nil if the remaining usage is never reached.
	Seconds *float64 `json:"seconds"`
}

type checkResult struct {
	Errors   []string    `json:"errors"`
	Warnings []string    `json:"warnings"`
	Initial  *step       `json:"initial"`
	Steps    []timedStep `json:"steps"`
}

type settingsResponse struct {
	Path       string      `json:"path"`
	LimitBytes int64       `json:"limitBytes"`
	Source     *ruleSource `json:"source"`
	Rules      []ruleJSON  `json:"rules"`
	Error      string      `json:"error,omitempty"`
	Check      checkResult `json:"check"`
	Command    string      `json:"command"`
	Running    bool        `json:"running"`
}

func (s *server) currentLimit() int64 {
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	return cmp.Or(s.limit, defaultLimitBytes)
}

// loadSettings reads pcfcfg.yaml: its content, the rules applied to the demo session and their source.
func (s *server) loadSettings() ([]byte, []factory.ThrottlingRule, ruleSource, error) {
	path := s.pcfcfgPath()
	if path == "" {
		return nil, nil, ruleSource{}, errors.New("--core-dir is not set: cannot read or write pcfcfg.yaml")
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, ruleSource{}, err
	}
	cfg := &factory.Config{}
	if err := yaml.Unmarshal(content, cfg); err != nil {
		return nil, nil, ruleSource{}, fmt.Errorf("%s: %w", path, err)
	}
	rules, source := appliedRules(cfg, demoDnn, demoSnssai())
	return content, rules, source, nil
}

func rulesToJSON(rules []factory.ThrottlingRule) []ruleJSON {
	result := make([]ruleJSON, 0, len(rules))
	for _, r := range rules {
		result = append(result, ruleJSON{r.RemainingPercent, r.SessionAmbr.Uplink, r.SessionAmbr.Downlink})
	}
	return result
}

func rulesFromJSON(rules []ruleJSON) []factory.ThrottlingRule {
	result := make([]factory.ThrottlingRule, 0, len(rules))
	for _, r := range rules {
		result = append(result, factory.ThrottlingRule{
			RemainingPercent: r.RemainingPercent,
			SessionAmbr:      factory.SessionAmbr{Uplink: strings.TrimSpace(r.Uplink), Downlink: strings.TrimSpace(r.Downlink)},
		})
	}
	return result
}

func (s *server) getSettings(w http.ResponseWriter, _ *http.Request) {
	response := settingsResponse{
		Path: s.pcfcfgPath(), LimitBytes: s.currentLimit(), Rules: []ruleJSON{},
		Running: s.Collector.anyDemoRunning(),
	}
	response.Command = s.command(response.LimitBytes)
	content, rules, source, err := s.loadSettings()
	if err != nil {
		response.Error = err.Error()
		response.Check = checkResult{Errors: []string{}, Warnings: []string{}, Steps: []timedStep{}}
		writeJSON(w, http.StatusOK, response)
		return
	}
	response.Source, response.Rules = &source, rulesToJSON(rules)
	response.Check, _ = s.check(content, source.Profile, response.LimitBytes, rules)
	writeJSON(w, http.StatusOK, response)
}

func decodeSettings(w http.ResponseWriter, r *http.Request) (settingsRequest, bool) {
	var request settingsRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Malformed request: " + err.Error()})
		return request, false
	}
	return request, true
}

func (s *server) checkSettings(w http.ResponseWriter, r *http.Request) {
	request, ok := decodeSettings(w, r)
	if !ok {
		return
	}
	content, _, source, err := s.loadSettings()
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	result, _ := s.check(content, source.Profile, request.LimitBytes, rulesFromJSON(request.Rules))
	writeJSON(w, http.StatusOK, result)
}

// check validates the limit and the rules, and returns the configuration file they make.
func (s *server) check(content []byte, profile int, limit int64, rules []factory.ThrottlingRule) (checkResult, []byte) {
	result := checkResult{Errors: []string{}, Warnings: []string{}, Steps: []timedStep{}}
	if limit < 1 || limit > maxLimitBytes {
		result.Errors = append(result.Errors, "The quota must be a whole number of bytes from 1 to 999,999,999,999,999")
	}
	updated, err := replaceRules(content, profile, rules)
	if err != nil {
		result.Errors = append(result.Errors, "Cannot rewrite pcfcfg.yaml: "+err.Error())
		return result, nil
	}
	if _, err = parsePCFConfig(updated); err != nil {
		result.Errors = append(result.Errors, "The PCF rejects the configuration: "+strings.TrimPrefix(err.Error(), "PCF configuration check: "))
		return result, nil
	}
	initial, steps, err := expectedSteps(rules)
	result.Initial = initial
	if err != nil {
		if errors.Is(err, errNoSteps) {
			result.Errors = append(result.Errors, "No rule changes the rate (below 100% remaining, with a rate other than the rule before it): demo.sh would refuse to run")
		} else {
			result.Errors = append(result.Errors, "The SMF cannot encode a rate: "+err.Error())
		}
		return result, nil
	}

	for _, r := range rules {
		for _, rate := range []string{r.SessionAmbr.Uplink, r.SessionAmbr.Downlink} {
			if bps, err := parseSessionAMBRBps(rate); err == nil && bps%1000 != 0 {
				result.Warnings = append(result.Warnings, fmt.Sprintf(
					"At %d%% remaining, the rate %s is not a multiple of 1 Kbps: the UPF truncates it to %d kbps, so the live page's comparison will not match",
					r.RemainingPercent, rate, bps/1000))
			}
		}
	}
	if steps[0].DLBps >= iperfBps {
		result.Warnings = append(result.Warnings, fmt.Sprintf(
			"The DL rate of the first step, %s, is not below 20 Mbps: iperf sends 20 Mbps, so no slowdown would show", steps[0].Downlink))
	}
	result.Steps = estimateSteps(limit, rules, initial, steps)
	if last := result.Steps[len(result.Steps)-1]; last.Seconds == nil {
		result.Warnings = append(result.Warnings,
			"The last step will never happen (the rate before it is 0, so usage stops growing): demo.sh would wait for it and fail")
	} else if *last.Seconds > lastStepDeadline {
		result.Warnings = append(result.Warnings, fmt.Sprintf(
			"The last step is expected at about %.0f s, later than %d s: iperf runs for 50 s by default, so demo.sh would wait for it and fail; TRAFFIC_SECONDS=0 keeps the traffic running and lifts this limit",
			*last.Seconds, lastStepDeadline))
	}
	if len(result.Errors) > 0 {
		return result, nil
	}
	return result, updated
}

// estimateSteps estimates when each step happens after iperf3 starts: each stretch of usage, from
// one rule's remaining usage to the next, at min(20 Mbps, the Session-AMBR DL in force). The first
// stretch is at 20 Mbps, or at the DL of the rule of 100%.
func estimateSteps(limit int64, rules []factory.ThrottlingRule, initial *step, steps []step) []timedStep {
	rate := float64(iperfBps)
	if initial != nil {
		rate = math.Min(rate, float64(initial.DLBps))
	}
	sorted := slices.Clone(rules)
	slices.SortStableFunc(sorted, func(a, b factory.ThrottlingRule) int {
		return cmp.Compare(b.RemainingPercent, a.RemainingPercent)
	})
	reached := map[int64]float64{} // remainingPercent -> seconds
	seconds, remaining := 0.0, limit
	for _, rule := range sorted {
		if rule.RemainingPercent >= 100 {
			continue
		}
		at := limit * rule.RemainingPercent / 100
		if remaining > at {
			seconds += float64(remaining-at) * 8 / rate // +Inf at 0 bps
			remaining = at
		}
		reached[rule.RemainingPercent] = seconds
		if dl, err := parseSessionAMBRBps(rule.SessionAmbr.Downlink); err == nil {
			rate = math.Min(float64(iperfBps), float64(dl))
		}
	}
	result := make([]timedStep, 0, len(steps))
	for _, st := range steps {
		timed := timedStep{step: st, Bytes: limit * st.Percent / 100}
		if t := reached[st.Percent]; !math.IsInf(t, 0) && !math.IsNaN(t) {
			timed.Seconds = &t
		}
		result = append(result, timed)
	}
	return result
}

type saveResponse struct {
	Saved   bool         `json:"saved"`
	Backup  string       `json:"backup,omitempty"`
	Command string       `json:"command,omitempty"`
	Check   *checkResult `json:"check,omitempty"`
	Error   string       `json:"error,omitempty"`
}

func (s *server) saveSettings(w http.ResponseWriter, r *http.Request) {
	request, ok := decodeSettings(w, r)
	if !ok {
		return
	}
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	if s.Collector.anyDemoRunning() {
		writeJSON(w, http.StatusConflict, saveResponse{Error: "A demo is running: save again after it ends"})
		return
	}
	content, _, source, err := s.loadSettings()
	if err != nil {
		writeJSON(w, http.StatusConflict, saveResponse{Error: err.Error()})
		return
	}
	rules := rulesFromJSON(request.Rules)
	result, updated := s.check(content, source.Profile, request.LimitBytes, rules)
	if len(result.Errors) > 0 || updated == nil {
		writeJSON(w, http.StatusUnprocessableEntity, saveResponse{Check: &result, Error: "The settings have errors: nothing was saved"})
		return
	}
	backup, err := s.writeConfig(content, updated, rules)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, saveResponse{Check: &result, Error: err.Error()})
		return
	}
	s.limit = request.LimitBytes
	writeJSON(w, http.StatusOK, saveResponse{
		Saved: true, Backup: filepath.Base(backup), Command: s.command(request.LimitBytes), Check: &result,
	})
}

// writeConfig backs pcfcfg.yaml up, replaces it, then reads and validates it again. On failure the
// backup is put back.
func (s *server) writeConfig(original, updated []byte, rules []factory.ThrottlingRule) (string, error) {
	path := s.pcfcfgPath()
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	now := time.Now()
	if s.Now != nil {
		now = s.Now()
	}
	backup := path + ".bak." + now.Format("20060102-150405")
	for i := 1; exists(backup); i++ {
		backup = fmt.Sprintf("%s.bak.%s.%d", path, now.Format("20060102-150405"), i)
	}
	if err := os.WriteFile(backup, original, info.Mode().Perm()); err != nil {
		return "", fmt.Errorf("backup failed: %w", err)
	}
	if err := replaceFile(path, updated, info.Mode().Perm()); err != nil {
		return "", fmt.Errorf("write failed: %w", err)
	}
	cfg, err := readPCFConfig(path)
	if err == nil {
		got, _ := appliedRules(cfg, demoDnn, demoSnssai())
		want := slices.Clone(rules)
		slices.SortStableFunc(want, func(a, b factory.ThrottlingRule) int {
			return cmp.Compare(b.RemainingPercent, a.RemainingPercent)
		})
		if len(got) != 0 || len(want) != 0 {
			if !reflect.DeepEqual(got, want) {
				err = errors.New("the rules read back differ from the ones written")
			}
		}
	}
	if err != nil {
		if restoreErr := replaceFile(path, original, info.Mode().Perm()); restoreErr != nil {
			return "", fmt.Errorf("check after writing failed (%v), and so did restoring (%v): restore %s by hand", err, restoreErr, backup)
		}
		return "", fmt.Errorf("check after writing failed, the file was restored: %w", err)
	}
	return backup, nil
}

// replaceFile writes content to a temporary file next to path and renames it over path.
func replaceFile(path string, content []byte, perm fs.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(content); err == nil {
		err = tmp.Chmod(perm)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

var shellSafe = regexp.MustCompile(`^[A-Za-z0-9_./:=@%+,-]+$`)

func shellQuote(s string) string {
	if shellSafe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// command is the demo.sh command line for the settings saved; flags not given stay variables.
func (s *server) command(limit int64) string {
	arg := func(value, variable string) string {
		if value == "" {
			return `"$` + variable + `"`
		}
		return shellQuote(value)
	}
	return fmt.Sprintf("SEED_FIXTURE=1 LIMIT_BYTES=%d bash %s %s %s %s %s %s", limit, shellQuote(s.DemoScript),
		arg(s.CoreDir, "CORE_DIR"), arg(s.RanDir, "RAN_DIR"), arg(s.GTP5GTunnel, "GTP5G_TUNNEL"),
		arg(s.SourceNS, "SOURCE_NS"), arg(s.RunsDir, "RUNS_DIR"))
}

func (s *server) getLive(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.Collector.Snapshot())
}

// demoScript finds measurements/demo.sh next to the console's directory.
func demoScript() string {
	if exe, err := os.Executable(); err == nil {
		if exe, err = filepath.EvalSymlinks(exe); err == nil {
			if script := filepath.Join(filepath.Dir(exe), "..", "demo.sh"); exists(script) {
				return filepath.Clean(script)
			}
		}
	}
	if wd, err := os.Getwd(); err == nil {
		if script := filepath.Join(wd, "..", "demo.sh"); exists(script) {
			return filepath.Clean(script)
		}
	}
	return "measurements/demo.sh"
}

func absolute(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	return filepath.Abs(path)
}

func runServe(ctx context.Context, args []string) error {
	flags := newServeFlags()
	if err := flags.parse(args); err != nil {
		return err
	}
	if err := checkListen(flags.listen); err != nil {
		return err
	}
	s := &server{SourceNS: flags.sourceNS, DemoScript: demoScript()}
	for _, p := range []struct {
		value string
		dst   *string
	}{{flags.coreDir, &s.CoreDir}, {flags.ranDir, &s.RanDir}, {flags.gtp5gTunnel, &s.GTP5GTunnel}, {flags.runs, &s.RunsDir}} {
		abs, err := absolute(p.value)
		if err != nil {
			return err
		}
		*p.dst = abs
	}
	s.Collector = &Collector{RunsDir: s.RunsDir, GTP5GTunnel: s.GTP5GTunnel, Runner: execRunner{}}

	listener, err := net.Listen("tcp", flags.listen)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.Collector.Start(ctx)
	httpServer := &http.Server{Handler: s.handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, done := context.WithTimeout(context.Background(), 2*time.Second)
		defer done()
		_ = httpServer.Shutdown(shutdown)
	}()
	fmt.Fprintf(os.Stderr, "umc-console: http://%s/\n", listener.Addr())
	if err := httpServer.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
