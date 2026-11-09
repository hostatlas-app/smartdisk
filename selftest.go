// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

package main

// Drive self-tests (ATA SMART EXECUTE OFF-LINE IMMEDIATE). The drive tests
// itself; the short test takes a few minutes, the extended test reads the whole
// surface and can take many hours. Starting a test does not change any data.

import (
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"
)

// selfTestState decodes the self-test fields of a SMART data sector.
func selfTestState(data []byte) *AtaSmartDataInfo {
	if len(data) < 512 {
		return nil
	}
	st := &AtaSmartDataInfo{}
	b := data[363]
	st.SelfTest.Status.Value = int(b)
	st.SelfTest.Status.String = selfTestStatus[b>>4]
	if b>>4 == 0xF {
		rem := int(b&0xF) * 10
		st.SelfTest.Status.RemainingPercent = &rem
	}
	st.SelfTest.PollingMinutes.Short = int(data[372])
	ext := int(data[373])
	if ext == 0xFF {
		ext = int(binary.LittleEndian.Uint16(data[375:]))
	}
	st.SelfTest.PollingMinutes.Extended = ext
	return st
}

// selfTestRunning returns the remaining percentage of a running self-test.
func (s *SmartData) selfTestRunning() (int, bool) {
	if s == nil || s.AtaSmartData == nil || s.AtaSmartData.SelfTest.Status.Value>>4 != 0xF {
		return 0, false
	}
	if r := s.AtaSmartData.SelfTest.Status.RemainingPercent; r != nil {
		return *r, true
	}
	return 0, true
}

func minutesString(m int) string {
	if m >= 120 {
		return fmt.Sprintf("about %d h %02d min", m/60, m%60)
	}
	return fmt.Sprintf("about %d min", max(m, 1))
}

// selfTestOps abstracts the two ways of talking to a drive.
type selfTestOps struct {
	read        func() (*SmartData, error) // current SMART state
	start       func(sub byte) error       // 1 short, 2 extended, 0x7F abort
	interrupted <-chan os.Signal           // Ctrl-C (USB session only; nil otherwise)
}

func cmdSelftest(args []string) int {
	fs := flag.NewFlagSet("selftest", flag.ContinueOnError)
	extended := fs.Bool("extended", false, "run the extended self-test (whole surface, many hours on large disks)")
	status := fs.Bool("status", false, "only show the state of the current / last self-test")
	abort := fs.Bool("abort", false, "abort a running self-test (USB disks only)")
	wait := fs.Bool("wait", false, "wait for the extended test to finish (the short test is always awaited)")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "Usage: smartdisk selftest [<disk>] [-extended [-wait]] [-status] [-abort]\n"+
			"       (USB disks need sudo)")
		fs.PrintDefaults()
	}
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) > 1 || (len(pos) == 0 && !interactive()) {
		fs.Usage()
		return 2
	}
	disks, err := selectDisks(pos, false)
	if errors.Is(err, errQuit) {
		return 0
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 1
	}
	d := disks[0]

	var final *SmartData // set when a test finished; reported after the session
	run := func(ops selfTestOps) int {
		switch {
		case *status:
			return showSelfTestState(d, ops)
		case *abort:
			if err := ops.start(0x7F); err != nil {
				fmt.Fprintln(os.Stderr, "Error:", err)
				return 1
			}
			fmt.Println("Self-test aborted.")
			return 0
		}
		var code int
		code, final = runSelfTest(d, ops, *extended, *wait || !*extended)
		return code
	}
	report := func(code int) int {
		if final != nil {
			printReport(d, final, nil)
			offerUpload(d, final)
		}
		return code
	}

	if d.USB == nil {
		if *abort {
			fmt.Fprintln(os.Stderr, "macOS offers no way to abort a self-test on internal drives.")
			return 1
		}
		return report(run(selfTestOps{
			read:  func() (*SmartData, error) { return readNativeSMART(d.ID) },
			start: func(sub byte) error { return startNativeSelfTest(d.ID, sub == 2) },
		}))
	}

	if os.Geteuid() != 0 {
		fmt.Fprintf(os.Stderr, "Self-tests on USB disks need root privileges:\n  sudo %s selftest %s\n", os.Args[0], d.ID)
		return 1
	}
	logf := func(f string, a ...any) { fmt.Fprintln(os.Stderr, col(cDim, "  "+fmt.Sprintf(f, a...))) }
	code := 1
	err = withUSBSession(d, logf, func(sd *satDev) error {
		db := loadDriveDB()
		code = run(selfTestOps{
			read: func() (*SmartData, error) {
				raw, err := sd.readAll(func(string, ...any) {})
				if raw == nil || raw.identify == nil {
					return nil, err
				}
				s := raw.toSmartData(db)
				s.Source = "USB (ATA PASS-THROUGH)"
				return s, err
			},
			start:       func(sub byte) error { return sd.ataNonData(0xB0, 0xD4, sub, 0x4F, 0xC2) },
			interrupted: sd.interrupted,
		})
		return nil
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 1
	}
	// The disk is back with macOS here, so the report and the upload question
	// do not keep it ejected.
	return report(code)
}

func showSelfTestState(d *Disk, ops selfTestOps) int {
	s, err := ops.read()
	if !s.hasSMART() {
		fmt.Fprintln(os.Stderr, "Error: no SMART data:", err)
		return 1
	}
	header(d.ID + " · " + s.ModelName + " · self-test")
	if rem, ok := s.selfTestRunning(); ok {
		row("State", col(cCyan, fmt.Sprintf("running – %d %% remaining", rem)))
	} else {
		row("State", "no self-test running")
	}
	printSelfTestLog(s)
	return 0
}

func printSelfTestLog(s *SmartData) {
	tests := s.selfTests()
	if len(tests) == 0 {
		row("Last self-test", col(cDim, "none recorded"))
		return
	}
	for i, t := range tests {
		if i == 5 {
			break
		}
		c := cGreen
		if t.Status.Passed != nil && !*t.Status.Passed {
			c = cRed
		} else if t.Status.Passed == nil {
			c = cDim
		}
		label := ""
		if i == 0 {
			label = "Self-test log"
		}
		row(label, fmt.Sprintf("%-18s %s  at %s h", t.Type.String, col(c, t.Status.String), thousands(t.LifetimeHours)))
	}
}

// runSelfTest starts a test; when it waits for the result it returns the
// final SMART data so the caller can print the report.
func runSelfTest(d *Disk, ops selfTestOps, extended, wait bool) (int, *SmartData) {
	s, err := ops.read()
	if !s.hasSMART() {
		fmt.Fprintln(os.Stderr, "Error: no SMART data:", err)
		return 1, nil
	}
	if s.NvmeLog != nil {
		fmt.Fprintln(os.Stderr, "macOS does not let programs start self-tests on NVMe SSDs – smartdisk can only run them on SATA drives\n(internal or over USB).")
		return 1, nil
	}
	if rem, ok := s.selfTestRunning(); ok {
		fmt.Printf("A self-test is already running (%d %% remaining). Use -status to check it", rem)
		if d.USB != nil {
			fmt.Print(" or -abort to stop it")
		}
		fmt.Println(".")
		return 1, nil
	}
	kind, sub, minutes := "short", byte(1), 2
	if st := s.AtaSmartData; st != nil {
		minutes = max(st.SelfTest.PollingMinutes.Short, 1)
		if extended {
			minutes = max(st.SelfTest.PollingMinutes.Extended, 1)
		}
	}
	if extended {
		kind, sub = "extended", 2
	}
	header(fmt.Sprintf("%s · %s · %s self-test", d.ID, s.ModelName, kind))
	row("Expected duration", minutesString(minutes)+" (drive's own estimate)")
	if err := ops.start(sub); err != nil {
		fmt.Fprintln(os.Stderr, "Error starting the self-test:", err)
		return 1, nil
	}
	row("Started", time.Now().Format("15:04:05"))

	if !wait {
		fmt.Println()
		fmt.Println("The drive now tests itself in the background. Keep it connected and powered;")
		fmt.Println("normal use is possible but slows the test down. Check the progress with:")
		cmd := "smartdisk selftest -status " + d.ID
		if d.USB != nil {
			cmd = "sudo " + cmd
		}
		fmt.Println("  " + cmd)
		fmt.Println()
		return 0, nil
	}

	pr := &progress{on: isTerminal(os.Stderr)}
	deadline := time.Now().Add(time.Duration(minutes*3+10) * time.Minute)
	start := time.Now()
	for {
		select {
		case <-time.After(10 * time.Second):
		case <-ops.interrupted:
			pr.clear()
			if err := ops.start(0x7F); err == nil {
				fmt.Println("Stopped – the self-test was aborted.")
			}
			return 130, nil
		}
		cur, err := ops.read()
		if !cur.hasSMART() {
			pr.clear()
			fmt.Fprintln(os.Stderr, "Error reading the progress:", err)
			return 1, nil
		}
		rem, running := cur.selfTestRunning()
		if !running {
			pr.clear()
			s = cur
			break
		}
		pr.show(true, "  Self-test running: %3d %% done · %s elapsed", 100-rem, fmtDur(time.Since(start)))
		if time.Now().After(deadline) {
			pr.clear()
			fmt.Println("The self-test takes longer than expected; it keeps running in the background.")
			return 1, nil
		}
	}

	fmt.Println()
	if tests := s.selfTests(); len(tests) > 0 {
		t := tests[0]
		ok := t.Status.Passed != nil && *t.Status.Passed
		c := cGreen
		if !ok {
			c = cRed
		}
		row("Result", col(cBold+c, "● "+t.Status.String))
	}
	fmt.Println()
	if tests := s.selfTests(); len(tests) > 0 && tests[0].Status.Passed != nil && !*tests[0].Status.Passed {
		return 3, s
	}
	return 0, s
}
