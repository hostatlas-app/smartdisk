// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

// Package plist decodes XML property lists, as printed by `diskutil -plist`
// and `ioreg -a`, into plain Go values without external dependencies.
//
// Value types: Dict (map[string]any), []any, string, int64, uint64 (integers
// above MaxInt64), float64, bool and []byte. <date> is returned as string.
package plist

import (
	"bytes"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Dict is a decoded <dict>.
type Dict map[string]any

// MaxDepth bounds nesting so hostile input cannot exhaust the stack.
const MaxDepth = 256

var errDepth = errors.New("plist: nesting too deep")

// Parse decodes the first value inside <plist> (or the first value at all).
func Parse(data []byte) (any, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("plist: %w", err)
		}
		if se, ok := tok.(xml.StartElement); ok && se.Name.Local != "plist" {
			return decode(dec, se, 0)
		}
	}
}

// ParseDict decodes a property list whose top-level value is a <dict>.
func ParseDict(data []byte) (Dict, error) {
	v, err := Parse(data)
	if err != nil {
		return nil, err
	}
	d, ok := v.(Dict)
	if !ok {
		return nil, fmt.Errorf("plist: top-level value is %T, not a dict", v)
	}
	return d, nil
}

func decode(dec *xml.Decoder, se xml.StartElement, depth int) (any, error) {
	if depth > MaxDepth {
		return nil, errDepth
	}
	switch se.Name.Local {
	case "dict":
		d := Dict{}
		key, haveKey := "", false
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
					haveKey = true
					continue
				}
				v, err := decode(dec, t, depth+1)
				if err != nil {
					return nil, err
				}
				if !haveKey {
					return nil, errors.New("plist: dict value without key")
				}
				d[key] = v
				haveKey = false
			case xml.EndElement:
				return d, nil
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
				v, err := decode(dec, t, depth+1)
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
		return nil, fmt.Errorf("plist: invalid integer %q", s)
	case "real":
		f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if err != nil {
			return nil, fmt.Errorf("plist: invalid real %q", s)
		}
		return f, nil
	case "data":
		b, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(s), ""))
		if err != nil {
			return nil, fmt.Errorf("plist: invalid data: %w", err)
		}
		return b, nil
	case "string", "date":
		return s, nil
	}
	return nil, fmt.Errorf("plist: unknown element <%s>", se.Name.Local)
}

// String returns d[k] if it is a string.
func (d Dict) String(k string) string {
	s, _ := d[k].(string)
	return s
}

// Int returns d[k] as int64 (0 if absent or not numeric). uint64 values above
// MaxInt64 are clamped instead of wrapping around.
func (d Dict) Int(k string) int64 {
	switch v := d[k].(type) {
	case int64:
		return v
	case uint64:
		if v > 1<<63-1 {
			return 1<<63 - 1
		}
		return int64(v)
	case float64:
		return int64(v)
	}
	return 0
}

// Bool returns d[k] and whether it was present as a boolean.
func (d Dict) Bool(k string) (val, ok bool) {
	val, ok = d[k].(bool)
	return
}

// Dict returns d[k] if it is a dict.
func (d Dict) Dict(k string) Dict {
	v, _ := d[k].(Dict)
	return v
}

// Array returns d[k] if it is an array.
func (d Dict) Array(k string) []any {
	v, _ := d[k].([]any)
	return v
}
