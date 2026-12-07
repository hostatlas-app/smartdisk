// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package macos

import "fmt"

var ioStages = map[int]string{1: "driver plug-in", 2: "SMART interface", 3: "identify data", 4: "SMART data"}

var ioReturns = map[uint32]string{
	0xe00002c1: "not permitted",
	0xe00002c5: "device is opened exclusively by another program",
	0xe00002c7: "not supported",
	0xe00002d6: "timeout",
}

// IOReturnString describes an IOKit return code and the step that failed.
func IOReturnString(kr uint32, stage int) string {
	msg, ok := ioReturns[kr]
	if !ok {
		msg = fmt.Sprintf("0x%08x", kr)
	}
	step, ok := ioStages[stage]
	if !ok {
		step = "IOKit"
	}
	return step + ": " + msg
}
