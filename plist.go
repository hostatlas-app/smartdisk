// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

package main

import (
	"bytes"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

// parsePlist decodes an XML property list (as produced by `diskutil -plist`
// or `ioreg -a`) into plain Go values: map[string]any, []any, string,
// int64/uint64, float64, bool and []byte.
func parsePlist(data []byte) (any, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("plist: %w", err)
		}
		if se, ok := tok.(xml.StartElement); ok && se.Name.Local != "plist" {
			return decodePlistValue(dec, se)
		}
	}
}

func decodePlistValue(dec *xml.Decoder, se xml.StartElement) (any, error) {
	switch se.Name.Local {
	case "dict":
		m := map[string]any{}
		key := ""
		for {
			tok, err := dec.Token()
			if err != nil {
				return nil, err
			}
			switch t := tok.(type) {
			case xml.StartElement:
				if t.Name.Local == "key" {
					if err := dec.DecodeElement(&key, &t); err != nil {
						return nil, err
					}
					continue
				}
				v, err := decodePlistValue(dec, t)
				if err != nil {
					return nil, err
				}
				m[key] = v
			case xml.EndElement:
				return m, nil
			}
		}
	case "array":
		arr := []any{}
		for {
			tok, err := dec.Token()
			if err != nil {
				return nil, err
			}
			switch t := tok.(type) {
			case xml.StartElement:
				v, err := decodePlistValue(dec, t)
				if err != nil {
					return nil, err
				}
				arr = append(arr, v)
			case xml.EndElement:
				return arr, nil
			}
		}
	case "true":
		return true, dec.Skip()
	case "false":
		return false, dec.Skip()
	}

	var s string
	if err := dec.DecodeElement(&s, &se); err != nil {
		return nil, err
	}
	switch se.Name.Local {
	case "integer":
		s = strings.TrimSpace(s)
		if i, err := strconv.ParseInt(s, 10, 64); err == nil {
			return i, nil
		}
		if u, err := strconv.ParseUint(s, 10, 64); err == nil {
			return u, nil
		}
		return s, nil
	case "real":
		f, _ := strconv.ParseFloat(strings.TrimSpace(s), 64)
		return f, nil
	case "data":
		b, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(s), ""))
		if err != nil {
			return nil, nil
		}
		return b, nil
	default: // string, date
		return s, nil
	}
}

// runPlist runs a command that prints an XML plist and decodes it.
func runPlist(name string, args ...string) (any, error) {
	out, err := exec.Command(name, args...).Output()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok && len(ee.Stderr) > 0 {
			return nil, fmt.Errorf("%s: %s", name, strings.TrimSpace(string(ee.Stderr)))
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
	}
	return parsePlist(out)
}

func pStr(m map[string]any, k string) string {
	if v, ok := m[k].(string); ok {
		return v
	}
	return ""
}

func pInt(m map[string]any, k string) int64 {
	switch v := m[k].(type) {
	case int64:
		return v
	case uint64:
		return int64(v)
	case float64:
		return int64(v)
	}
	return 0
}

func pBool(m map[string]any, k string) (val, ok bool) {
	val, ok = m[k].(bool)
	return
}
