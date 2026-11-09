// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

package main

// HostAtlas disk cloud: uploads a report (including the unmodified data
// sectors read from the drive) and receives a unique report ID.

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strings"
	"time"
)

// defaultCloudURL is the production endpoint; SMARTDISK_CLOUD_URL overrides it.
const defaultCloudURL = "https://smartdisk-cloud.akyroslabs.workers.dev"

func cloudURL() (string, error) {
	u := strings.TrimRight(os.Getenv("SMARTDISK_CLOUD_URL"), "/")
	if u == "" {
		u = defaultCloudURL
	}
	if u == "" {
		return "", errors.New("no cloud endpoint configured – set SMARTDISK_CLOUD_URL")
	}
	return u, nil
}

var httpClient = &http.Client{Timeout: 30 * time.Second}

const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// normaliseKey must match normaliseKey in cloud/src/index.ts (the server
// additionally applies Unicode NFKC, which is a no-op for ASCII).
func normaliseKey(s string) string { return strings.ToUpper(strings.Join(strings.Fields(s), " ")) }

// driveID is the stable cloud ID of a physical drive, derived from model and
// serial number exactly like driveIdFor in cloud/src/index.ts. It returns ""
// for non-ASCII input, where only the server's value is authoritative.
func driveID(model, serial string) string {
	m, s := normaliseKey(model), normaliseKey(serial)
	if m == "" || s == "" {
		return ""
	}
	for _, r := range m + s {
		if r > 0x7e {
			return ""
		}
	}
	sum := sha256.Sum256([]byte("smartdisk-drive-v1\x00" + m + "\x00" + s))
	var b strings.Builder
	for i := 0; i < 10; i++ {
		if i == 5 {
			b.WriteByte('-')
		}
		b.WriteByte(crockford[sum[i]&31])
	}
	return "HD-" + b.String()
}

func cloudRequest(method, path string, body []byte) (*http.Response, error) {
	base, err := cloudURL()
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest(method, base+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "smartdisk/"+version)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return httpClient.Do(req)
}

func cloudError(resp *http.Response) error {
	var e struct {
		Error string `json:"error"`
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if json.Unmarshal(b, &e) == nil && e.Error != "" {
		return fmt.Errorf("cloud: %s (HTTP %d)", e.Error, resp.StatusCode)
	}
	return fmt.Errorf("cloud: HTTP %d", resp.StatusCode)
}

// ---- payload ------------------------------------------------------------------

type cloudPayload struct {
	Schema     int               `json:"schema"`
	Client     map[string]string `json:"client"`
	CapturedAt string            `json:"captured_at"`
	Source     string            `json:"source"`
	Disk       cloudDisk         `json:"disk"`
	Summary    cloudSummary      `json:"summary"`
	Attributes []AtaAttr         `json:"attributes,omitempty"`
	NVMe       *NvmeHealth       `json:"nvme,omitempty"`
	DevStats   *DevStats         `json:"device_statistics,omitempty"`
	Farm       *FarmInfo         `json:"seagate_farm,omitempty"`
	ReadTest   *ReadTestResult   `json:"read_test,omitempty"`
	Raw        map[string]string `json:"raw,omitempty"`      // base64 of the unmodified sectors
	Smartctl   json.RawMessage   `json:"smartctl,omitempty"` // smartctl's original output
}

type cloudDisk struct {
	Model         string            `json:"model"`
	Serial        string            `json:"serial"`
	Firmware      string            `json:"firmware,omitempty"`
	Family        string            `json:"family,omitempty"`
	CapacityBytes int64             `json:"capacity_bytes,omitempty"`
	Protocol      string            `json:"protocol,omitempty"`
	Transport     string            `json:"transport,omitempty"`
	RotationRate  *int              `json:"rotation_rate,omitempty"`
	USB           map[string]string `json:"usb,omitempty"`
}

type cloudSummary struct {
	Health        string   `json:"health"`
	Reasons       []string `json:"reasons,omitempty"`
	Notes         []string `json:"notes,omitempty"`
	PowerOnHours  *int64   `json:"power_on_hours,omitempty"`
	PowerCycles   *int64   `json:"power_cycles,omitempty"`
	TemperatureC  *int     `json:"temperature_c,omitempty"`
	LifePercent   *int     `json:"life_percent,omitempty"`
	Reallocated   *int64   `json:"reallocated,omitempty"`
	Pending       *int64   `json:"pending,omitempty"`
	Uncorrectable *int64   `json:"uncorrectable,omitempty"`
	MediaErrors   *int64   `json:"media_errors,omitempty"`
	BytesRead     *int64   `json:"bytes_read,omitempty"`
	BytesWritten  *int64   `json:"bytes_written,omitempty"`
	// Independent power-on hour records used to detect reset SMART data.
	DevstatPowerOnHours *int64         `json:"devstat_power_on_hours,omitempty"`
	FarmPowerOnHours    *int64         `json:"farm_power_on_hours,omitempty"`
	FarmPowerCycles     *int64         `json:"farm_power_cycles,omitempty"`
	Recording           string         `json:"recording,omitempty"`
	Manufactured        string         `json:"manufactured,omitempty"`
	HighestTemperatureC *int64         `json:"highest_temperature_c,omitempty"`
	LastSelfTest        *cloudSelfTest `json:"last_self_test,omitempty"`
}

type cloudSelfTest struct {
	Type          string `json:"type"`
	Status        string `json:"status"`
	Passed        *bool  `json:"passed,omitempty"`
	LifetimeHours int64  `json:"lifetime_hours"`
}

func ptr[T any](v T) *T { return &v }

// buildPayload assembles the upload. It deliberately contains no host name,
// user name or other information about the computer except the macOS version.
func buildPayload(d *Disk, s *SmartData) ([]byte, error) { return buildPayloadWithTest(d, s, nil) }

// buildPayloadWithTest also includes the result of a read test.
func buildPayloadWithTest(d *Disk, s *SmartData, rt *ReadTestResult) ([]byte, error) {
	if !s.hasSMART() {
		return nil, errors.New("no SMART data – USB disks need `-usb` (with sudo)")
	}
	if strings.TrimSpace(s.SerialNumber) == "" || strings.TrimSpace(s.ModelName) == "" {
		return nil, errors.New("the drive did not report a model and serial number")
	}
	h := evaluate(s)
	p := cloudPayload{
		Schema:     1,
		Client:     map[string]string{"name": "smartdisk", "version": version, "os": macOSVersion(), "arch": runtime.GOARCH},
		CapturedAt: time.Now().UTC().Format(time.RFC3339),
		Source:     s.Source,
		Disk: cloudDisk{
			Model:        s.ModelName,
			Serial:       s.SerialNumber,
			Firmware:     s.FirmwareVersion,
			Family:       s.ModelFamily,
			Protocol:     s.Device.Protocol,
			Transport:    d.Protocol,
			RotationRate: s.RotationRate,
		},
		Summary:  cloudSummary{Health: h.Level.label(), Reasons: h.Reasons, Notes: h.Hints, Recording: recording(s)},
		NVMe:     s.NvmeLog,
		DevStats: s.DevStats,
		Farm:     s.Farm,
	}
	if d := s.DevStats; d != nil {
		p.Summary.DevstatPowerOnHours = d.PowerOnHours
		p.Summary.HighestTemperatureC = d.HighestTemp
	}
	if f := s.Farm; f != nil {
		p.Summary.FarmPowerOnHours = ptr(f.PowerOnHours)
		p.Summary.FarmPowerCycles = ptr(f.PowerCycles)
		p.Summary.Manufactured = f.Assembled
	}
	p.Disk.CapacityBytes = d.Size
	if s.UserCapacity.Bytes > 0 {
		p.Disk.CapacityBytes = s.UserCapacity.Bytes
	}
	if d.Internal {
		p.Disk.Transport += " (internal)"
	}
	if u := d.USB; u != nil {
		p.Disk.USB = map[string]string{
			"vendor_id": fmt.Sprintf("%04x", u.VendorID), "product_id": fmt.Sprintf("%04x", u.ProductID),
			"vendor": u.Vendor, "product": u.Product,
		}
	}
	if s.PowerOnTime != nil {
		p.Summary.PowerOnHours = ptr(s.PowerOnTime.Hours)
	}
	p.Summary.PowerCycles = s.PowerCycleCount
	if s.Temperature != nil {
		p.Summary.TemperatureC = ptr(s.Temperature.Current)
	}
	if h.LifePercent >= 0 {
		p.Summary.LifePercent = ptr(h.LifePercent)
	}
	for id, dst := range map[int]**int64{5: &p.Summary.Reallocated, 197: &p.Summary.Pending, 198: &p.Summary.Uncorrectable} {
		if a := s.attr(id); a != nil {
			*dst = ptr(a.Raw.Value)
		}
	}
	if n := s.NvmeLog; n != nil {
		p.Summary.MediaErrors = ptr(n.MediaErrors)
	}
	if v := s.bytesRead(); v >= 0 {
		p.Summary.BytesRead = ptr(v)
	}
	if v := s.bytesWritten(); v >= 0 {
		p.Summary.BytesWritten = ptr(v)
	}
	p.Attributes = s.AtaSmartAttributes.Table
	p.ReadTest = rt
	if tests := s.selfTests(); len(tests) > 0 {
		t := tests[0]
		p.Summary.LastSelfTest = &cloudSelfTest{Type: t.Type.String, Status: t.Status.String, Passed: t.Status.Passed, LifetimeHours: t.LifetimeHours}
	}
	if len(s.Raw) > 0 {
		p.Raw = map[string]string{}
		for k, v := range s.Raw {
			p.Raw[k] = base64.StdEncoding.EncodeToString(v)
		}
	}
	if len(s.SmartctlJSON) > 0 && json.Valid(s.SmartctlJSON) {
		p.Smartctl = s.SmartctlJSON
	}
	return json.Marshal(p)
}

type cloudResult struct {
	ID        string   `json:"id"`
	URL       string   `json:"url"`
	DriveID   string   `json:"drive_id"`
	DriveURL  string   `json:"drive_url"`
	Limited   bool     `json:"-"` // daily limit reached; this is the latest stored report
	SHA256    string   `json:"sha256"`
	CreatedAt string   `json:"created_at"`
	Duplicate bool     `json:"duplicate"`
	Flags     []string `json:"flags"`
	Drive     struct {
		Reports   int    `json:"reports"`
		FirstSeen string `json:"first_seen"`
	} `json:"drive"`
}

// uploadReport sends the payload and verifies that the server stored exactly
// these bytes (its SHA-256 must match ours).
func uploadReport(body []byte) (*cloudResult, error) {
	resp, err := cloudRequest("POST", "/v1/reports", body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests {
		// Daily limit for this drive: the cloud returns its latest stored report.
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		var lim struct {
			Error  string       `json:"error"`
			Latest *cloudResult `json:"latest"`
		}
		if json.Unmarshal(b, &lim) == nil && lim.Latest != nil && lim.Latest.ID != "" {
			lim.Latest.Limited = true
			return lim.Latest, nil
		}
		return nil, fmt.Errorf("cloud: %s (HTTP 429)", lim.Error)
	}
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return nil, cloudError(resp)
	}
	var r cloudResult
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return nil, fmt.Errorf("cloud: unexpected response: %w", err)
	}
	sum := sha256.Sum256(body)
	if local := hex.EncodeToString(sum[:]); r.SHA256 != local {
		return nil, fmt.Errorf("cloud: checksum mismatch (sent %s, stored %s)", local, r.SHA256)
	}
	return &r, nil
}

var flagText = map[string]string{
	"power_on_hours_decreased":      "power-on hours are lower than in an earlier report – SMART data may have been reset",
	"power_cycles_decreased":        "power cycles are lower than in an earlier report – SMART data may have been reset",
	"reallocated_sectors_decreased": "reallocated sectors are lower than in an earlier report – SMART data may have been reset",
	"capacity_changed":              "capacity differs from an earlier report",
	"firmware_changed":              "firmware differs from an earlier report",
	"smart_hours_mismatch":          "SMART power-on hours are far lower than the drive's own logs show – the SMART data was probably reset",
}

func flagDescription(f string) string {
	if t, ok := flagText[f]; ok {
		return t
	}
	return f
}

// printCloudRows adds the cloud result to a disk report.
func printCloudRows(r *cloudResult) {
	if r.Limited {
		row("Cloud", col(cYellow, "daily limit for this drive reached (2 per 24 h) – showing the latest stored report"))
	}
	row("Cloud report ID", col(cBold+cCyan, r.ID))
	row("Verify at", r.URL)
	if r.DriveID != "" {
		row("Cloud drive ID", col(cBold+cCyan, r.DriveID))
		row("Drive history", r.DriveURL)
	}
	if !r.Limited {
		row("SHA-256", col(cDim, r.SHA256))
	}
	hist := fmt.Sprintf("%d report(s) for this drive, first on %s", r.Drive.Reports, strings.SplitN(r.Drive.FirstSeen, "T", 2)[0])
	row("Cloud history", hist)
	for _, f := range r.Flags {
		row("Cloud warning", col(cYellow, flagDescription(f)))
	}
	fmt.Fprintln(out)
}

// ---- commands -------------------------------------------------------------------

// readDiskSMART reads SMART natively, or over USB when requested (root).
func readDiskSMART(d *Disk, viaUSB bool) (*SmartData, error) {
	if d.USB == nil || !viaUSB {
		return readSmart(d.ID)
	}
	logf := func(f string, a ...any) { fmt.Fprintln(os.Stderr, col(cDim, "  "+fmt.Sprintf(f, a...))) }
	raw, err := readUSBSMART(d, logf)
	if raw == nil || raw.identify == nil {
		return nil, err
	}
	s := raw.toSmartData(loadDriveDB())
	s.Source = "USB (ATA PASS-THROUGH)"
	return s, err
}

func cmdUpload(args []string) int {
	fs := flag.NewFlagSet("upload", flag.ContinueOnError)
	viaUSB := fs.Bool("usb", false, "read SMART of USB disks over USB (needs sudo and libusb; briefly ejects them)")
	yes := fs.Bool("y", false, "upload without asking")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "Usage: smartdisk upload [<disk>…] [-usb] [-y]")
		fs.PrintDefaults()
	}
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	base, err := cloudURL()
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 1
	}
	if *viaUSB && os.Geteuid() != 0 {
		fmt.Fprintln(os.Stderr, "-usb needs root privileges: sudo smartdisk upload -usb …")
		return 1
	}
	disks, err := selectDisks(pos, true)
	if errors.Is(err, errQuit) {
		return 0
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 1
	}

	type item struct {
		d    *Disk
		s    *SmartData
		body []byte
	}
	var items []item
	for _, d := range disks {
		if d.USB != nil && !*viaUSB {
			fmt.Fprintf(os.Stderr, "%s: skipped – USB disk; reading its SMART data needs: sudo smartdisk upload -usb %s\n", d.ID, d.ID)
			continue
		}
		s, serr := readDiskSMART(d, *viaUSB)
		body, err := buildPayload(d, s)
		if err != nil {
			if serr != nil {
				err = serr
			}
			fmt.Fprintf(os.Stderr, "%s: skipped – %v\n", d.ID, err)
			continue
		}
		items = append(items, item{d, s, body})
	}
	if len(items) == 0 {
		return 1
	}

	if !*yes && interactive() {
		fmt.Printf("\nThe following will be stored permanently in the HostAtlas disk cloud (%s):\n", base)
		for _, it := range items {
			fmt.Printf("  • %s  %s  serial %s  (%s)\n", it.d.ID, it.s.ModelName, it.s.SerialNumber, humanBytes(float64(len(it.body))))
		}
		fmt.Println(col(cDim, "  Contents: drive identity, SMART values and the unmodified SMART data sectors,\n"+
			"  smartdisk and macOS version. No host name, user name or files."))
		fmt.Print("Upload? [y/N] ")
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
			fmt.Println("Nothing uploaded.")
			return 0
		}
	}

	failed := 0
	for _, it := range items {
		r, err := uploadReport(it.body)
		fmt.Println()
		header(it.d.ID + " · " + it.s.ModelName)
		if err != nil {
			row("Upload", col(cRed, err.Error()))
			failed++
			continue
		}
		state := "stored"
		switch {
		case r.Limited:
			state = "not stored again – daily limit for this drive reached"
		case r.Duplicate:
			state = "already stored (identical data)"
		}
		row("Upload", col(cGreen, "● "+state))
		printCloudRows(r)
	}
	if failed > 0 {
		return 1
	}
	return 0
}

func cmdLookup(args []string) int {
	var path string
	switch {
	case len(args) == 1 && strings.HasPrefix(strings.ToUpper(args[0]), "HA-"):
		return lookupID(args[0])
	case len(args) == 1 && strings.HasPrefix(strings.ToUpper(args[0]), "HD-"):
		path = "/v1/drives/" + url.PathEscape(strings.ToUpper(args[0]))
	case len(args) == 2:
		path = "/v1/drives?" + url.Values{"model": {args[0]}, "serial": {args[1]}}.Encode()
	default:
		fmt.Fprintln(os.Stderr, "Usage: smartdisk lookup <report-id>        (HA-XXXXX-XXXXX)\n"+
			"       smartdisk lookup <drive-id>         (HD-XXXXX-XXXXX)\n"+
			"       smartdisk lookup <model> <serial>   (quote the model if it contains spaces)")
		return 2
	}
	resp, err := cloudRequest("GET", path, nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, cloudError(resp))
		return 1
	}
	var h struct {
		DriveID       string `json:"drive_id"`
		URL           string `json:"url"`
		Model, Serial string
		Count         int
		Reports       []struct {
			ID           string   `json:"id"`
			CreatedAt    string   `json:"created_at"`
			Health       string   `json:"health"`
			PowerOnHours *int64   `json:"power_on_hours"`
			PowerCycles  *int64   `json:"power_cycles"`
			Reallocated  *int64   `json:"reallocated"`
			Flags        []string `json:"flags"`
		}
	}
	if err := json.NewDecoder(resp.Body).Decode(&h); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 1
	}
	header(fmt.Sprintf("%s · %s · %d report(s)", h.DriveID, h.Model, h.Count))
	row("Serial number", h.Serial)
	row("Drive page", h.URL)
	fmt.Println()
	n := func(v *int64) string {
		if v == nil {
			return "–"
		}
		return thousands(*v)
	}
	fmt.Println(col(cBold, fmt.Sprintf("  %-11s %-15s %-9s %10s %8s %8s", "DATE", "REPORT", "HEALTH", "HOURS", "CYCLES", "REALLOC")))
	for _, r := range h.Reports {
		fmt.Printf("  %-11s %-15s %s %10s %8s %8s\n", strings.SplitN(r.CreatedAt, "T", 2)[0], r.ID,
			pad(col(levelColor(r.Health), r.Health), 9), n(r.PowerOnHours), n(r.PowerCycles), n(r.Reallocated))
		for _, f := range r.Flags {
			fmt.Printf("  %s%s\n", strings.Repeat(" ", 28), col(cYellow, "▲ "+flagDescription(f)))
		}
	}
	return 0
}

func levelColor(h string) string {
	switch h {
	case "GOOD":
		return cGreen
	case "CAUTION":
		return cYellow
	case "BAD":
		return cRed
	}
	return cDim
}

func lookupID(id string) int {
	resp, err := cloudRequest("GET", "/v1/reports/"+url.PathEscape(strings.ToUpper(id)), nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, cloudError(resp))
		return 1
	}
	var r struct {
		ID        string `json:"id"`
		DriveID   string `json:"drive_id"`
		CreatedAt string `json:"created_at"`
		Drive     struct {
			Model, Serial, Firmware, Protocol, Transport string
			CapacityBytes                                *int64 `json:"capacity_bytes"`
		}
		Summary struct {
			Health        string
			PowerOnHours  *int64 `json:"power_on_hours"`
			PowerCycles   *int64 `json:"power_cycles"`
			TemperatureC  *int64 `json:"temperature_c"`
			Reallocated   *int64
			Pending       *int64
			Uncorrectable *int64
		}
		Flags  []string
		Source string
		SHA256 string `json:"sha256"`
		Links  struct{ Page, Raw, Drive, History string }
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 1
	}
	n := func(v *int64, unit string) string {
		if v == nil {
			return ""
		}
		return thousands(*v) + unit
	}
	header(r.ID + " · " + r.Drive.Model)
	row("Health", col(cBold+levelColor(r.Summary.Health), "● "+r.Summary.Health))
	for _, f := range r.Flags {
		row("Cloud warning", col(cYellow, flagDescription(f)))
	}
	row("Recorded", strings.Replace(strings.SplitN(r.CreatedAt, ".", 2)[0], "T", " ", 1)+" UTC")
	row("Model", r.Drive.Model)
	row("Serial number", r.Drive.Serial)
	row("Drive ID", r.DriveID)
	row("Firmware", r.Drive.Firmware)
	if r.Drive.CapacityBytes != nil {
		row("Capacity", humanBytes(float64(*r.Drive.CapacityBytes)))
	}
	row("Power-on hours", n(r.Summary.PowerOnHours, " h"))
	row("Power cycles", n(r.Summary.PowerCycles, ""))
	row("Temperature", n(r.Summary.TemperatureC, " °C"))
	row("Reallocated", n(r.Summary.Reallocated, ""))
	row("Pending", n(r.Summary.Pending, ""))
	row("Uncorrectable", n(r.Summary.Uncorrectable, ""))
	row("Data source", r.Source)
	row("SHA-256", col(cDim, r.SHA256))
	row("Page", r.Links.Page)
	row("Drive page", r.Links.Drive)
	row("Original data", r.Links.Raw)
	fmt.Println()
	return 0
}

// askUpload explains the cloud and asks whether to upload (default: no).
func askUpload(what, drive string) bool {
	if !interactive() || os.Getenv("SMARTDISK_NO_UPLOAD_PROMPT") != "" {
		return false
	}
	if _, err := cloudURL(); err != nil {
		return false
	}
	if drive == "" {
		drive = "its drive ID"
	}
	fmt.Println(col(cDim, "  The HostAtlas disk cloud is an open database of disk checks. Your check is stored unmodified\n"+
		"  and gets its own report ID, which you can share – e.g. when selling the drive. All checks of this\n"+
		"  drive are kept together under "+drive+", so anyone can see how it has changed over time.\n"+
		"  Only drive data is sent – no host name, user name or files."))
	fmt.Print(col(cBold, "Upload "+what+" to the HostAtlas disk cloud? [y/N] "))
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	a := strings.ToLower(strings.TrimSpace(line))
	if a != "y" && a != "yes" {
		fmt.Println()
		return false
	}
	return true
}

// uploadAndPrint uploads a check (optionally with a read test) and prints the result.
func uploadAndPrint(d *Disk, s *SmartData, rt *ReadTestResult) {
	body, err := buildPayloadWithTest(d, s, rt)
	if err != nil {
		fmt.Println(col(cYellow, "  Not uploaded: "+err.Error()))
		fmt.Println()
		return
	}
	r, err := uploadReport(body)
	if err != nil {
		fmt.Println(col(cRed, "  Upload failed: "+err.Error()))
		fmt.Println()
		return
	}
	fmt.Println()
	state := "stored"
	switch {
	case r.Limited:
		state = "not stored again – daily limit for this drive reached"
	case r.Duplicate:
		state = "already stored (identical data)"
	}
	row("Upload", col(cGreen, "● "+state))
	printCloudRows(r)
}

// offerUpload asks after an interactive check whether the report should be
// stored in the cloud.
func offerUpload(d *Disk, s *SmartData) {
	if !s.hasSMART() {
		return
	}
	if askUpload("this check", driveID(s.ModelName, s.SerialNumber)) {
		uploadAndPrint(d, s, nil)
	}
}

// offerTestUpload asks after a read test whether to upload it together with
// the drive's SMART data (read only after a yes – USB disks are ejected for it).
func offerTestUpload(d *Disk, rt *ReadTestResult) {
	if d.USB != nil && usbSMARTUnsupported(d) != "" {
		return // no SMART data available, so no identity to store the test under
	}
	if !askUpload("this read test together with the drive's SMART data", "") {
		return
	}
	s, err := readDiskSMART(d, d.USB != nil)
	if !s.hasSMART() {
		msg := "no SMART data"
		if err != nil {
			msg = err.Error()
		}
		fmt.Println(col(cYellow, "  Not uploaded: "+msg))
		fmt.Println()
		return
	}
	uploadAndPrint(d, s, rt)
}
