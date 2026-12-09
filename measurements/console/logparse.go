package main

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	nasie "github.com/free5gc/nas/ie"
)

// Parsing the PCF, SMF, UE and gNB logs of a demo run (run.*/private/*.log). Only the parsed fields
// leave this file: the logs hold subscriber data and are never served.

var ansiEscape = regexp.MustCompile(`\x1b\[[0-9;]*m`)

// Core network NFs (free5gc util logger): "<RFC3339Nano> [INFO][PCF][SMpolicy] message".
var (
	pcfThrottled = regexp.MustCompile(`UMC: SM policy \[[^\]]*\] throttled: (\d+) of (\d+) bytes of \[([^\]]*)\] ` +
		`remaining, Session-AMBR UL (.+?) DL (.+)$`)
	pcfReported = regexp.MustCompile(`UMC: SM policy \[[^\]]*\]: \d+ bytes used, (\d+) of (\d+) bytes of \[([^\]]*)\] remaining`)
	pcfStarted  = regexp.MustCompile(`UMC: session usage monitoring \[([^\]]*)\] for SM policy \[[^\]]*\], ` +
		`volume threshold \d+ bytes \((\d+) of (\d+) bytes remaining\)`)
	smfQERUpdated = regexp.MustCompile(`Session-AMBR QER\[\d+\] on UPF\[[^\]]*\] updated: UL (.+?) DL (.+)$`)
	smfURR        = regexp.MustCompile(`UMC: (?:install|update) monitoring URR\[\d+\] for usage monitoring data ` +
		`\[([^\]]*)\] on UPF\[[^\]]*\], volume threshold (\d+) bytes`)
	smfURRStopped = regexp.MustCompile(`UMC: no new threshold for usage monitoring data \[([^\]]*)\]`)
)

// Simulator (free-ran-ue, Go log package, local time): "2026/12/07 14:19:50 [INFO][UE][PDU] message".
const simulatorTimeLayout = "2006/01/02 15:04:05"

// simulatorLocation is the time zone of the simulator's logs: the console runs on the same host.
var simulatorLocation = time.Local

var (
	simulatorTime = regexp.MustCompile(`^(\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2}) `)
	ueAMBR        = regexp.MustCompile(`PDU session AMBR( updated)?: SessAMBR\[UL:(\d+)\*(\w+),DL:(\d+)\*(\w+)\]`)
	gnbAMBR       = regexp.MustCompile(`Applied PDU session AMBR .*ul=(\d+) bps dl=(\d+) bps`)
)

// nasUnitBps maps the unit strings of the NAS Session-AMBR (BitRateTypeStrings of
// github.com/free5gc/nas/ie, e.g. "16M") to bps. TS 24.501 table 9.11.4.14.1: unit 1 is 1 Kbps,
// each next unit 4 times the one before, and every fifth unit starts the next 1000 multiple.
var nasUnitBps = func() map[string]int64 {
	units := make(map[string]int64, len(nasie.BitRateTypeStrings))
	for unit, name := range nasie.BitRateTypeStrings {
		group, shift := (int(unit)-1)/5, (int(unit)-1)%5
		bps := int64(1000) << (2 * shift)
		for range group {
			bps *= 1000
		}
		units[name] = bps
	}
	return units
}()

// ambrEvent is a Session-AMBR logged by an NF or the simulator.
type ambrEvent struct {
	Time    time.Time
	ULBps   int64
	DLBps   int64
	Text    string // as logged, e.g. "UL 10 Mbps DL 10 Mbps"
	Initial bool   // the UE's Session-AMBR at PDU session establishment
}

type usageEvent struct {
	Time      time.Time
	Remaining int64
	Limit     int64
}

type thresholdEvent struct {
	Time  time.Time
	Bytes int64 // 0: monitoring stopped
}

// runLogs holds the events of the logs of one run.
type runLogs struct {
	PCFThrottles []ambrEvent
	QERUpdates   []ambrEvent
	UEAMBR       []ambrEvent
	GNBAMBR      []ambrEvent
	Usage        []usageEvent
	URR          []thresholdEvent
}

// add parses one line of the log of source (pcf, smf, ue or gnb).
func (l *runLogs) add(source, line string) {
	line = ansiEscape.ReplaceAllString(strings.TrimRight(line, "\r\n"), "")
	switch source {
	case "pcf", "smf":
		stamp, message, ok := strings.Cut(line, " ")
		if !ok {
			return
		}
		at, err := time.Parse(time.RFC3339Nano, stamp)
		if err != nil {
			return
		}
		if source == "pcf" {
			l.addPCF(at, message)
		} else {
			l.addSMF(at, message)
		}
	case "ue", "gnb":
		m := simulatorTime.FindStringSubmatch(line)
		if m == nil {
			return
		}
		at, err := time.ParseInLocation(simulatorTimeLayout, m[1], simulatorLocation)
		if err != nil {
			return
		}
		if source == "ue" {
			l.addUE(at, line)
		} else {
			l.addGNB(at, line)
		}
	}
}

func (l *runLogs) addPCF(at time.Time, message string) {
	if m := pcfThrottled.FindStringSubmatch(message); m != nil && m[3] == demoLimitID {
		if event, ok := configuredAMBR(at, m[4], m[5]); ok {
			l.PCFThrottles = append(l.PCFThrottles, event)
		}
		l.addUsage(at, m[1], m[2])
	} else if m := pcfReported.FindStringSubmatch(message); m != nil && m[3] == demoLimitID {
		l.addUsage(at, m[1], m[2])
	} else if m := pcfStarted.FindStringSubmatch(message); m != nil && m[1] == demoLimitID {
		l.addUsage(at, m[2], m[3])
	}
}

func (l *runLogs) addUsage(at time.Time, remaining, limit string) {
	r, err1 := strconv.ParseInt(remaining, 10, 64)
	n, err2 := strconv.ParseInt(limit, 10, 64)
	if err1 == nil && err2 == nil {
		l.Usage = append(l.Usage, usageEvent{Time: at, Remaining: r, Limit: n})
	}
}

func (l *runLogs) addSMF(at time.Time, message string) {
	if m := smfQERUpdated.FindStringSubmatch(message); m != nil {
		if event, ok := configuredAMBR(at, m[1], m[2]); ok {
			l.QERUpdates = append(l.QERUpdates, event)
		}
	} else if m := smfURR.FindStringSubmatch(message); m != nil && m[1] == demoLimitID {
		if bytes, err := strconv.ParseInt(m[2], 10, 64); err == nil {
			l.URR = append(l.URR, thresholdEvent{Time: at, Bytes: bytes})
		}
	} else if m := smfURRStopped.FindStringSubmatch(message); m != nil && m[1] == demoLimitID {
		l.URR = append(l.URR, thresholdEvent{Time: at})
	}
}

// configuredAMBR parses a Session-AMBR the PCF and SMF log as configured, e.g. "10 Mbps".
func configuredAMBR(at time.Time, ul, dl string) (ambrEvent, bool) {
	ulBps, err1 := parseSessionAMBRBps(ul)
	dlBps, err2 := parseSessionAMBRBps(dl)
	if err1 != nil || err2 != nil {
		return ambrEvent{}, false
	}
	return ambrEvent{Time: at, ULBps: ulBps, DLBps: dlBps, Text: "UL " + ul + " DL " + dl}, true
}

func (l *runLogs) addUE(at time.Time, line string) {
	m := ueAMBR.FindStringSubmatch(line)
	if m == nil {
		return
	}
	ulUnit, ok1 := nasUnitBps[m[3]]
	dlUnit, ok2 := nasUnitBps[m[5]]
	ul, err1 := strconv.ParseInt(m[2], 10, 64)
	dl, err2 := strconv.ParseInt(m[4], 10, 64)
	if !ok1 || !ok2 || err1 != nil || err2 != nil {
		return
	}
	l.UEAMBR = append(l.UEAMBR, ambrEvent{
		Time: at, ULBps: ul * ulUnit, DLBps: dl * dlUnit, Initial: m[1] == "",
		Text: "UL " + m[2] + "×" + m[3] + " DL " + m[4] + "×" + m[5],
	})
}

func (l *runLogs) addGNB(at time.Time, line string) {
	m := gnbAMBR.FindStringSubmatch(line)
	if m == nil {
		return
	}
	ul, err1 := strconv.ParseInt(m[1], 10, 64)
	dl, err2 := strconv.ParseInt(m[2], 10, 64)
	if err1 == nil && err2 == nil {
		l.GNBAMBR = append(l.GNBAMBR, ambrEvent{Time: at, ULBps: ul, DLBps: dl})
	}
}

// logTail reads the lines appended to a file since the last read.
type logTail struct {
	path    string
	offset  int64
	partial []byte
}

// maxLogRead bounds one read, so that a large log is caught up over a few polls.
const maxLogRead = 4 << 20

// lines returns the complete lines appended since the last call. A missing file has no lines yet.
func (t *logTail) lines() ([]string, error) {
	file, err := os.Open(t.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() < t.offset {
		t.offset, t.partial = 0, nil
	}
	if _, err = file.Seek(t.offset, io.SeekStart); err != nil {
		return nil, err
	}
	chunk, err := io.ReadAll(io.LimitReader(file, maxLogRead))
	if err != nil {
		return nil, err
	}
	t.offset += int64(len(chunk))
	data := append(t.partial, chunk...)
	end := bytes.LastIndexByte(data, '\n')
	if end < 0 {
		t.partial = data
		return nil, nil
	}
	t.partial = append([]byte(nil), data[end+1:]...)
	return strings.Split(string(data[:end]), "\n"), nil
}
