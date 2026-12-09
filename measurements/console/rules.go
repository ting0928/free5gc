package main

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"gopkg.in/yaml.v2"

	"github.com/free5gc/openapi/models"
	"github.com/free5gc/pcf/pkg/factory"
)

// The demo session. demo.sh and seed-quota.sh use these fixed values.
const (
	demoSupi    = "imsi-208930000000001"
	demoDnn     = "internet"
	demoSst     = 1
	demoSd      = "010203"
	demoLimitID = "umc-limit-1"
)

func demoSnssai() *models.Snssai { return &models.Snssai{Sst: demoSst, Sd: demoSd} }

// readPCFConfig reads and validates a PCF configuration file as the PCF does at start-up.
func readPCFConfig(path string) (*factory.Config, error) {
	cfg := &factory.Config{}
	if err := factory.InitConfigFactory(path, cfg); err != nil {
		return nil, err
	}
	if err := validatePCFConfig(cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}

// parsePCFConfig is readPCFConfig for content in memory: InitConfigFactory unmarshals the file the
// same way.
func parsePCFConfig(content []byte) (*factory.Config, error) {
	cfg := &factory.Config{}
	if err := yaml.Unmarshal(content, cfg); err != nil {
		return nil, fmt.Errorf("[Factory] %+v", err)
	}
	if err := validatePCFConfig(cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}

// validateMu serializes Validate, which writes the global TagMap of govalidator.
var validateMu sync.Mutex

func validatePCFConfig(cfg *factory.Config) error {
	validateMu.Lock()
	defer validateMu.Unlock()
	if _, err := cfg.Validate(); err != nil {
		return fmt.Errorf("PCF configuration check: %w", err)
	}
	return nil
}

// ruleSource names the throttling rule list the PCF applies to a session.
type ruleSource struct {
	// Profile is the index in throttlingProfiles, -1 for the unscoped throttlingRules.
	Profile int    `json:"profile"`
	Label   string `json:"label"`
}

// appliedRules returns the throttling rules the PCF applies to a session, and where they come from.
// It selects the rules as GetThrottlingRulesForSession does, which does not tell which profile
// matched: matchesProfile repeats ThrottlingProfile.matches (NFs/pcf/pkg/factory/usage_monitoring.go).
func appliedRules(cfg *factory.Config, dnn string, snssai *models.Snssai) ([]factory.ThrottlingRule, ruleSource) {
	defaultSource := ruleSource{Profile: -1, Label: "throttlingRules (default)"}
	if cfg == nil || cfg.Configuration == nil || cfg.Configuration.UsageMonitoring == nil {
		return nil, defaultSource
	}
	usageMonitoring := cfg.Configuration.UsageMonitoring
	for i, profile := range usageMonitoring.ThrottlingProfiles {
		if matchesProfile(profile, dnn, snssai) {
			return profile.ThrottlingRules, ruleSource{
				Profile: i,
				Label:   fmt.Sprintf("throttlingProfiles[%d] (%s)", i, profileScope(profile)),
			}
		}
	}
	return usageMonitoring.ThrottlingRules, defaultSource
}

func matchesProfile(p factory.ThrottlingProfile, dnn string, snssai *models.Snssai) bool {
	if p.Dnn != "" && !strings.EqualFold(p.Dnn, dnn) {
		return false
	}
	if p.Snssai == nil {
		return true
	}
	if snssai == nil || p.Snssai.Sst != snssai.Sst {
		return false
	}
	return p.Snssai.Sd == "" || strings.EqualFold(p.Snssai.Sd, snssai.Sd)
}

func profileScope(p factory.ThrottlingProfile) string {
	var scope []string
	if p.Dnn != "" {
		scope = append(scope, p.Dnn)
	}
	if s := p.Snssai; s != nil {
		if s.Sd != "" {
			scope = append(scope, fmt.Sprintf("%d/%s", s.Sst, s.Sd))
		} else {
			scope = append(scope, strconv.Itoa(int(s.Sst)))
		}
	}
	return strings.Join(scope, ", ")
}

// step is a Session-AMBR change the demo waits for on the UPF.
type step struct {
	Label    string `json:"label"`
	Percent  int64  `json:"percent"`
	Uplink   string `json:"uplink"`
	Downlink string `json:"downlink"`
	ULBps    int64  `json:"ulBps"`
	DLBps    int64  `json:"dlBps"`
}

// ULKbps and DLKbps are the MBR of the Session-AMBR QER, as the SMF sets it (bps / 1000).
func (s step) ULKbps() int64 { return s.ULBps / 1000 }
func (s step) DLKbps() int64 { return s.DLBps / 1000 }

var errNoSteps = errors.New("no throttling rule below 100% changes the Session-AMBR: the demo would not see any change")

// expectedSteps returns the Session-AMBR of a rule of 100%, which applies from the start of the
// session, if any, and the QER changes the rules cause as the remaining usage decreases. A rule
// whose QER rate equals the one of the rule before does not change the QER: the SMF sends no
// Update QER for it (ApplySessionAmbr, NFs/smf/internal/context/session_ambr.go).
func expectedSteps(rules []factory.ThrottlingRule) (*step, []step, error) {
	sorted := slices.Clone(rules)
	slices.SortStableFunc(sorted, func(a, b factory.ThrottlingRule) int {
		return cmp.Compare(b.RemainingPercent, a.RemainingPercent)
	})

	var initial *step
	var steps []step
	var previous *step
	for _, rule := range sorted {
		ul, err := sessionAMBRBps("uplink", rule.SessionAmbr.Uplink)
		if err != nil {
			return nil, nil, fmt.Errorf("remainingPercent %d: %w", rule.RemainingPercent, err)
		}
		dl, err := sessionAMBRBps("downlink", rule.SessionAmbr.Downlink)
		if err != nil {
			return nil, nil, fmt.Errorf("remainingPercent %d: %w", rule.RemainingPercent, err)
		}
		current := step{
			Percent: rule.RemainingPercent, Uplink: rule.SessionAmbr.Uplink, Downlink: rule.SessionAmbr.Downlink,
			ULBps: ul, DLBps: dl,
		}
		if rule.RemainingPercent >= 100 {
			initial = &current
			previous = &current
			continue
		}
		if previous != nil && previous.ULKbps() == current.ULKbps() && previous.DLKbps() == current.DLKbps() {
			continue
		}
		steps = append(steps, current)
		previous = &steps[len(steps)-1]
	}
	if len(steps) == 0 {
		return initial, nil, errNoSteps
	}
	for i := range steps {
		if len(steps) == 2 {
			steps[i].Label = []string{"mid", "low"}[i]
		} else {
			steps[i].Label = fmt.Sprintf("step%d", i+1)
		}
	}
	return initial, steps, nil
}

// boundary is a remaining allowed usage at which the PCF applies a throttling rule.
type boundary struct {
	Bytes    int64  `json:"bytes"`
	Percent  int64  `json:"percent"`
	Uplink   string `json:"uplink,omitempty"`
	Downlink string `json:"downlink,omitempty"`
}

// usageBoundaries returns the remaining allowed usage of each rule, highest first, as
// usageBoundaries of the PCF computes it (NFs/pcf/internal/sbi/processor/usage_policy.go), and 0,
// the exhausted allowed usage, where the monitoring stops.
func usageBoundaries(limit int64, rules []factory.ThrottlingRule) []boundary {
	var result []boundary
	exhausted := false
	for _, rule := range rules {
		result = append(result, boundary{
			Bytes: limit * rule.RemainingPercent / 100, Percent: rule.RemainingPercent,
			Uplink: rule.SessionAmbr.Uplink, Downlink: rule.SessionAmbr.Downlink,
		})
		exhausted = exhausted || rule.RemainingPercent == 0
	}
	if !exhausted {
		result = append(result, boundary{})
	}
	slices.SortStableFunc(result, func(a, b boundary) int { return cmp.Compare(b.Percent, a.Percent) })
	return result
}

// Rewriting the usageMonitoring block of pcfcfg.yaml.
//
// Only the block is replaced: from "  usageMonitoring:" to the next non-empty line indented by 2 or
// less. The block is generated again from the configuration in memory. Comments, and blank lines
// between entries, are kept with the entry they precede or end (rules are identified by their
// remainingPercent), so that the block of an unchanged configuration is generated byte for byte.

var usageMonitoringHeader = regexp.MustCompile(`^  usageMonitoring:`)

// usageMonitoringBlock returns the lines of content and the block's range in them. Each line keeps
// its newline.
func usageMonitoringBlock(content []byte) (lines []string, start, end int, err error) {
	lines = strings.SplitAfter(string(content), "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	start = -1
	for i, line := range lines {
		if usageMonitoringHeader.MatchString(line) {
			if start >= 0 {
				return nil, 0, 0, errors.New("usageMonitoring appears twice")
			}
			start = i
		}
	}
	if start < 0 {
		return nil, 0, 0, errors.New("no usageMonitoring block indented by 2 spaces under configuration")
	}
	end = len(lines)
	for i := start + 1; i < len(lines); i++ {
		text := strings.TrimRight(lines[i], "\r\n")
		if strings.TrimSpace(text) != "" && len(text)-len(strings.TrimLeft(text, " ")) <= 2 {
			end = i
			break
		}
	}
	for _, line := range lines[start:end] {
		if strings.Contains(line, "\r") || strings.Contains(line, "\t") {
			return nil, 0, 0, errors.New("usageMonitoring block contains a tab or CR")
		}
	}
	return lines, start, end, nil
}

// blockLayout holds what the generated block keeps from the original one.
type blockLayout struct {
	before   map[string][]string // comment and blank lines preceding an entry
	trailing map[string]string   // comment ending an entry's line, with the spaces before it
	tail     []string            // comment and blank lines after the last entry
}

type yamlLine struct {
	indent  int
	item    bool
	key     string
	value   string
	comment string
}

// parseYAMLLine parses a "[- ]key: value # comment" line of the block.
func parseYAMLLine(text string) (yamlLine, bool) {
	var line yamlLine
	body := strings.TrimLeft(text, " ")
	line.indent = len(text) - len(body)
	if rest, ok := strings.CutPrefix(body, "- "); ok {
		line.item = true
		body = strings.TrimLeft(rest, " ")
	}
	key, value, ok := strings.Cut(body, ":")
	if !ok || key == "" || strings.ContainsAny(key, " \"'#") {
		return line, false
	}
	if value != "" && value[0] != ' ' {
		return line, false
	}
	line.key = key
	commentAt := commentStart(value)
	line.value = strings.TrimSpace(value[:commentAt])
	line.comment = value[len(strings.TrimRight(value[:commentAt], " ")):]
	return line, true
}

// commentStart returns where the comment of a value starts, after the spaces before it, or the
// value's length.
func commentStart(value string) int {
	var quote byte
	for i := 0; i < len(value); i++ {
		switch c := value[i]; {
		case quote != 0:
			if c == '\\' && quote == '"' {
				i++
			} else if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '#' && (i == 0 || value[i-1] == ' '):
			return i
		}
	}
	return len(value)
}

// parseBlockLayout identifies each entry of the block by its path, as renderUsageMonitoring does.
func parseBlockLayout(block []string) blockLayout {
	layout := blockLayout{before: map[string][]string{}, trailing: map[string]string{}}
	type frame struct {
		column  int
		segment string
	}
	var frames []frame
	items := map[string]int{}
	path := func() string {
		var b strings.Builder
		for _, f := range frames {
			b.WriteString(f.segment)
		}
		return b.String()
	}
	pop := func(column int) {
		for len(frames) > 0 && frames[len(frames)-1].column >= column {
			frames = frames[:len(frames)-1]
		}
	}
	var pending []string
	for _, raw := range block {
		text := strings.TrimRight(raw, "\n")
		trimmed := strings.TrimSpace(text)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			pending = append(pending, raw)
			continue
		}
		line, ok := parseYAMLLine(text)
		if !ok {
			pending = nil
			continue
		}
		column := line.indent
		if line.item {
			pop(line.indent)
			parent := path()
			segment := fmt.Sprintf("[%d]", items[parent])
			items[parent]++
			if line.key == "remainingPercent" {
				segment = "[pct=" + line.value + "]"
			}
			frames = append(frames, frame{line.indent, segment})
			column = line.indent + 2
		}
		pop(column)
		frames = append(frames, frame{column, "." + line.key})
		id := path()
		if len(pending) > 0 {
			layout.before[id] = pending
			pending = nil
		}
		if line.comment != "" {
			layout.trailing[id] = line.comment
		}
	}
	layout.tail = pending
	return layout
}

type blockWriter struct {
	layout blockLayout
	out    strings.Builder
}

func (w *blockWriter) line(indent int, item bool, key, value, id string) {
	for _, raw := range w.layout.before[id] {
		w.out.WriteString(raw)
	}
	w.out.WriteString(strings.Repeat(" ", indent))
	if item {
		w.out.WriteString("- ")
	}
	w.out.WriteString(key + ":")
	if value != "" {
		w.out.WriteString(" " + value)
	}
	w.out.WriteString(w.layout.trailing[id] + "\n")
}

func (w *blockWriter) rules(indent int, base string, rules []factory.ThrottlingRule) {
	for _, rule := range rules {
		id := fmt.Sprintf("%s[pct=%d]", base, rule.RemainingPercent)
		w.line(indent, true, "remainingPercent", strconv.FormatInt(rule.RemainingPercent, 10), id+".remainingPercent")
		w.line(indent+2, false, "sessionAmbr", "", id+".sessionAmbr")
		w.line(indent+4, false, "uplink", yamlString(rule.SessionAmbr.Uplink), id+".sessionAmbr.uplink")
		w.line(indent+4, false, "downlink", yamlString(rule.SessionAmbr.Downlink), id+".sessionAmbr.downlink")
	}
}

// renderUsageMonitoring generates the usageMonitoring block, layout.tail included.
func renderUsageMonitoring(u *factory.UsageMonitoring, layout blockLayout) string {
	w := &blockWriter{layout: layout}
	const root = ".usageMonitoring"
	w.line(2, false, "usageMonitoring", "", root)
	if u != nil && len(u.ThrottlingRules) > 0 {
		w.line(4, false, "throttlingRules", "", root+".throttlingRules")
		w.rules(6, root+".throttlingRules", u.ThrottlingRules)
	}
	if u != nil && len(u.ThrottlingProfiles) > 0 {
		w.line(4, false, "throttlingProfiles", "", root+".throttlingProfiles")
		for i, profile := range u.ThrottlingProfiles {
			base := fmt.Sprintf("%s.throttlingProfiles[%d]", root, i)
			first := true
			entry := func(key, value string) {
				indent := 8
				if first {
					indent = 6
				}
				w.line(indent, first, key, value, base+"."+key)
				first = false
			}
			if profile.Dnn != "" {
				entry("dnn", yamlString(profile.Dnn))
			}
			if s := profile.Snssai; s != nil {
				entry("snssai", "")
				w.line(10, false, "sst", strconv.Itoa(int(s.Sst)), base+".snssai.sst")
				if s.Sd != "" {
					w.line(10, false, "sd", strconv.Quote(s.Sd), base+".snssai.sd")
				}
			}
			if len(profile.ThrottlingRules) > 0 {
				entry("throttlingRules", "")
				w.rules(10, base+".throttlingRules", profile.ThrottlingRules)
			}
		}
	}
	for _, raw := range layout.tail {
		w.out.WriteString(raw)
	}
	return w.out.String()
}

// yamlString writes s plain when YAML reads it back as the same string, else double-quoted.
func yamlString(s string) string {
	var parsed map[string]interface{}
	if s != "" && strings.TrimSpace(s) == s && !strings.ContainsAny(s, "\"'#:{}[],&*!|>%@`\\") &&
		yaml.Unmarshal([]byte("v: "+s), &parsed) == nil && parsed["v"] == s {
		return s
	}
	return strconv.Quote(s)
}

// sameYAML reports whether two YAML texts hold the same data.
func sameYAML(a, b string) bool {
	var va, vb interface{}
	if yaml.Unmarshal([]byte(a), &va) != nil || yaml.Unmarshal([]byte(b), &vb) != nil {
		return false
	}
	return reflect.DeepEqual(va, vb)
}

// replaceRules returns content with the throttling rules of the given source (a throttlingProfiles
// index, or -1 for the unscoped throttlingRules) replaced by rules, highest remainingPercent first.
// Everything outside the usageMonitoring block is kept byte for byte.
func replaceRules(content []byte, profile int, rules []factory.ThrottlingRule) ([]byte, error) {
	lines, start, end, err := usageMonitoringBlock(content)
	if err != nil {
		return nil, err
	}
	cfg := &factory.Config{}
	if err = yaml.Unmarshal(content, cfg); err != nil {
		return nil, fmt.Errorf("[Factory] %+v", err)
	}
	if cfg.Configuration == nil {
		return nil, errors.New("no configuration section")
	}
	block := strings.Join(lines[start:end], "")
	layout := parseBlockLayout(lines[start:end])
	usageMonitoring := cfg.Configuration.UsageMonitoring
	if !sameYAML(block, renderUsageMonitoring(usageMonitoring, layout)) {
		return nil, errors.New("usageMonitoring block has entries the console does not know: edit it by hand")
	}
	if usageMonitoring == nil {
		usageMonitoring = &factory.UsageMonitoring{}
	}

	sorted := slices.Clone(rules)
	slices.SortStableFunc(sorted, func(a, b factory.ThrottlingRule) int {
		return cmp.Compare(b.RemainingPercent, a.RemainingPercent)
	})
	switch {
	case profile < 0:
		usageMonitoring.ThrottlingRules = sorted
	case profile < len(usageMonitoring.ThrottlingProfiles):
		usageMonitoring.ThrottlingProfiles[profile].ThrottlingRules = sorted
	default:
		return nil, fmt.Errorf("no throttlingProfiles[%d]", profile)
	}

	rendered := renderUsageMonitoring(usageMonitoring, layout)
	if !strings.HasSuffix(block, "\n") {
		rendered = strings.TrimSuffix(rendered, "\n")
	}
	var out bytes.Buffer
	out.WriteString(strings.Join(lines[:start], ""))
	out.WriteString(rendered)
	out.WriteString(strings.Join(lines[end:], ""))
	return out.Bytes(), nil
}
