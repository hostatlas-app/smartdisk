// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package plist

import (
	"bytes"
	"strings"
	"testing"
)

// Shortened `diskutil info -plist disk12` output.
const diskutilInfo = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>BusProtocol</key>
	<string>USB</string>
	<key>DeviceBlockSize</key>
	<integer>512</integer>
	<key>DeviceIdentifier</key>
	<string>disk12</string>
	<key>Internal</key>
	<false/>
	<key>Writable</key>
	<true/>
	<key>TotalSize</key>
	<integer>12000105070592</integer>
	<key>Huge</key>
	<integer>18446744073709551615</integer>
	<key>Ratio</key>
	<real>0.5</real>
	<key>Blob</key>
	<data>
	AAEC
	/w==
	</data>
	<key>Modified</key>
	<date>2026-11-11T09:00:00Z</date>
	<key>Partitions</key>
	<array>
		<dict><key>Name</key><string>Elements Sp</string></dict>
		<string>x</string>
	</array>
</dict>
</plist>`

func TestParseDict(t *testing.T) {
	d, err := ParseDict([]byte(diskutilInfo))
	if err != nil {
		t.Fatal(err)
	}
	if d.String("BusProtocol") != "USB" || d.String("DeviceIdentifier") != "disk12" {
		t.Errorf("strings: %v", d)
	}
	if d.Int("TotalSize") != 12000105070592 || d.Int("DeviceBlockSize") != 512 {
		t.Errorf("ints: %d %d", d.Int("TotalSize"), d.Int("DeviceBlockSize"))
	}
	if d.Int("Huge") != 1<<63-1 {
		t.Errorf("uint64 above MaxInt64 must clamp, got %d", d.Int("Huge"))
	}
	if d.Int("Ratio") != 0 || d["Ratio"].(float64) != 0.5 {
		t.Errorf("real: %v", d["Ratio"])
	}
	if v, ok := d.Bool("Internal"); !ok || v {
		t.Error("Internal should be false")
	}
	if v, ok := d.Bool("Writable"); !ok || !v {
		t.Error("Writable should be true")
	}
	if _, ok := d.Bool("Missing"); ok {
		t.Error("missing key reported as present")
	}
	if b, _ := d["Blob"].([]byte); !bytes.Equal(b, []byte{0, 1, 2, 0xff}) {
		t.Errorf("data: %v", d["Blob"])
	}
	if d.String("Modified") != "2026-11-11T09:00:00Z" {
		t.Error("date")
	}
	parts := d.Array("Partitions")
	if len(parts) != 2 || parts[0].(Dict).String("Name") != "Elements Sp" {
		t.Errorf("array: %v", parts)
	}
	if d.Dict("Partitions") != nil || d.Array("BusProtocol") != nil || d.String("TotalSize") != "" {
		t.Error("type-mismatched accessors must return zero values")
	}
}

func TestParseTopLevelArray(t *testing.T) {
	v, err := Parse([]byte(`<plist><array><integer>1</integer><string>a</string></array></plist>`))
	if err != nil {
		t.Fatal(err)
	}
	if arr := v.([]any); len(arr) != 2 || arr[0].(int64) != 1 {
		t.Errorf("%v", arr)
	}
	if _, err := ParseDict([]byte(`<plist><array/></plist>`)); err == nil {
		t.Error("ParseDict must reject a non-dict top level")
	}
}

func TestParseErrors(t *testing.T) {
	for name, in := range map[string]string{
		"empty":         ``,
		"truncated":     `<plist><dict><key>a</key><string>x</string>`,
		"bad integer":   `<plist><dict><key>a</key><integer>12x</integer></dict></plist>`,
		"bad real":      `<plist><real>nope</real></plist>`,
		"bad data":      `<plist><data>!!!</data></plist>`,
		"unknown tag":   `<plist><blob>1</blob></plist>`,
		"value w/o key": `<plist><dict><string>x</string></dict></plist>`,
	} {
		if _, err := Parse([]byte(in)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	deep := strings.Repeat("<array>", MaxDepth+2) + strings.Repeat("</array>", MaxDepth+2)
	if _, err := Parse([]byte("<plist>" + deep + "</plist>")); err == nil {
		t.Error("excessive nesting must be rejected")
	}
}

func FuzzParse(f *testing.F) {
	f.Add([]byte(diskutilInfo))
	f.Add([]byte(`<plist><array><dict/></array></plist>`))
	f.Fuzz(func(t *testing.T, data []byte) {
		v, err := Parse(data) // must never panic or hang
		if err == nil && v == nil {
			// <true/> etc. always produce a value; nil only for errors.
			t.Fatal("nil value without error")
		}
	})
}
