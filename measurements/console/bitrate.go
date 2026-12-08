package main

import (
	"fmt"
	"strconv"
	"strings"
)

// Session-AMBR bit rates as the SMF accepts them.
//
// The PCF configuration check only matches the BitRate pattern of TS 29.571. The SMF also has to
// encode the rate on N1 (a 16-bit multiple of a unit, TS 24.501 table 9.11.4.14.1), N2 and N4, and
// fails at run time if it cannot. The logic below is copied from parseSessionAMBRRate and
// parseSessionAMBRBps in NFs/smf/internal/context/session_ambr_build.go, which is internal to the
// SMF module. Keep both in step.

// ngapSessionAMBRMaxBps is the largest Session-AMBR the SMF puts on N2.
const ngapSessionAMBRMaxBps int64 = 4000000000000

var sessionAMBRUnits = [...]string{"bps", "Kbps", "Mbps", "Gbps", "Tbps"}

// sessionAMBRBps returns the bit rate in bps, or the error of the SMF if it cannot encode it.
func sessionAMBRBps(direction, rate string) (int64, error) {
	bps, err := parseSessionAMBRBps(rate)
	if err != nil {
		return 0, fmt.Errorf("invalid %s Session-AMBR %q", direction, rate)
	}
	if bps > ngapSessionAMBRMaxBps {
		return 0, fmt.Errorf("%s Session-AMBR %q cannot be represented on N1, N2 and N4", direction, rate)
	}
	if bps == 0 {
		return 0, nil
	}
	for group, scale := 3, int64(1e12); group >= 0; group, scale = group-1, scale/1000 {
		for shift := 0; shift <= 4; shift++ {
			step := scale << (2 * shift)
			if bps%step == 0 && bps/step <= 65535 {
				return bps, nil
			}
		}
	}
	return 0, fmt.Errorf("%s Session-AMBR %q cannot be represented on N1, N2 and N4", direction, rate)
}

func parseSessionAMBRBps(rate string) (int64, error) {
	fields := strings.Fields(rate)
	if len(fields) != 2 {
		return 0, fmt.Errorf("invalid bitrate")
	}
	number, unit := fields[0], fields[1]
	whole, frac, dot := strings.Cut(number, ".")
	if whole == "" || (dot && frac == "") || strings.Trim(whole+frac, "0123456789") != "" {
		return 0, fmt.Errorf("invalid bitrate")
	}
	frac = strings.TrimRight(frac, "0")
	for magnitude, name := range sessionAMBRUnits {
		if name != unit || len(frac) > 3*magnitude {
			continue
		}
		bps, err := strconv.ParseInt(whole+frac+strings.Repeat("0", 3*magnitude-len(frac)), 10, 64)
		if err != nil {
			return 0, err
		}
		return bps, nil
	}
	return 0, fmt.Errorf("unknown bitrate unit")
}
