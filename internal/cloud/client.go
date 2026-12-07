// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

// Package cloud talks to the HostAtlas SmartDisk Cloud: it builds report uploads
// (including the unmodified sectors read from the drive), uploads them and
// looks up stored reports and drive histories.
package cloud

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// DefaultURL is the production endpoint.
const DefaultURL = "https://smartdisk.cloud"

// Client is a cloud API client. The zero value is not usable; use New.
type Client struct {
	BaseURL   string
	UserAgent string
	HTTP      *http.Client
}

// New returns a client for baseURL (DefaultURL if empty).
func New(baseURL, userAgent string) *Client {
	if baseURL = strings.TrimRight(baseURL, "/"); baseURL == "" {
		baseURL = DefaultURL
	}
	return &Client{BaseURL: baseURL, UserAgent: userAgent, HTTP: &http.Client{Timeout: 30 * time.Second}}
}

// APIError is an error response of the cloud.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("cloud: HTTP %d", e.Status)
	}
	return fmt.Sprintf("cloud: %s (HTTP %d)", e.Message, e.Status)
}

// IsNotFound reports whether err is the cloud's "not found" answer (HTTP 404).
func IsNotFound(err error) bool {
	var e *APIError
	return errors.As(err, &e) && e.Status == http.StatusNotFound
}

const maxResponse = 1 << 20

func (c *Client) do(ctx context.Context, method, path string, body []byte) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", c.UserAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return c.HTTP.Do(req)
}

func apiError(resp *http.Response, body []byte) *APIError {
	var e struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(body, &e)
	return &APIError{Status: resp.StatusCode, Message: e.Error}
}

// UploadResult is the cloud's answer to an upload.
type UploadResult struct {
	ID        string   `json:"id"`
	URL       string   `json:"url"`
	DriveID   string   `json:"drive_id"`
	DriveURL  string   `json:"drive_url"`
	SHA256    string   `json:"sha256"`
	CreatedAt string   `json:"created_at"`
	Duplicate bool     `json:"duplicate"`
	Flags     []string `json:"flags"`
	Drive     struct {
		Reports   int    `json:"reports"`
		FirstSeen string `json:"first_seen"`
	} `json:"drive"`
	// Limited is set when the drive's daily limit was reached: nothing was
	// stored and this is the latest report already stored for the drive.
	Limited bool `json:"-"`
}

// Upload stores a payload built by BuildPayload. It verifies that the server
// stored exactly these bytes (its SHA-256 must match ours).
func (c *Client) Upload(ctx context.Context, body []byte) (*UploadResult, error) {
	resp, err := c.do(ctx, http.MethodPost, "/v1/reports", body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return nil, err
	}
	switch resp.StatusCode {
	case http.StatusCreated, http.StatusOK:
	case http.StatusTooManyRequests:
		// Daily limit of the drive: the cloud returns its latest stored report.
		var lim struct {
			Latest *UploadResult `json:"latest"`
		}
		if json.Unmarshal(data, &lim) == nil && lim.Latest != nil && lim.Latest.ID != "" {
			lim.Latest.Limited = true
			return lim.Latest, nil
		}
		return nil, apiError(resp, data)
	default:
		return nil, apiError(resp, data)
	}
	var r UploadResult
	if err := json.Unmarshal(data, &r); err != nil || r.ID == "" {
		return nil, fmt.Errorf("cloud: unexpected response: %s", strings.TrimSpace(string(data[:min(len(data), 200)])))
	}
	sum := sha256.Sum256(body)
	if local := hex.EncodeToString(sum[:]); r.SHA256 != local {
		return nil, fmt.Errorf("cloud: checksum mismatch (sent %s, stored %s)", local, r.SHA256)
	}
	return &r, nil
}

// ErasureResult is where an erasure certificate is stored.
type ErasureResult struct {
	ID        string `json:"id"`
	URL       string `json:"url"`
	DriveID   string `json:"drive_id"`  // "" without a serial number
	DriveURL  string `json:"drive_url"` // "" without a serial number
	SHA256    string `json:"sha256"`
	CreatedAt string `json:"created_at"`
	Duplicate bool   `json:"duplicate"`
	Result    string `json:"result"`
}

// UploadErasure stores an erasure certificate built by BuildErasure, byte
// for byte; like Upload it checks that the server stored exactly these bytes.
func (c *Client) UploadErasure(ctx context.Context, body []byte) (*ErasureResult, error) {
	resp, err := c.do(ctx, http.MethodPost, "/v1/erasures", body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return nil, apiError(resp, data)
	}
	var r ErasureResult
	if err := json.Unmarshal(data, &r); err != nil || r.ID == "" {
		return nil, fmt.Errorf("cloud: unexpected response: %s", strings.TrimSpace(string(data[:min(len(data), 200)])))
	}
	sum := sha256.Sum256(body)
	if local := hex.EncodeToString(sum[:]); r.SHA256 != local {
		return nil, fmt.Errorf("cloud: checksum mismatch (sent %s, stored %s)", local, r.SHA256)
	}
	return &r, nil
}

// Report is a stored report as returned by GET /v1/reports/:id.
type Report struct {
	ID        string `json:"id"`
	DriveID   string `json:"drive_id"`
	CreatedAt string `json:"created_at"`
	Drive     struct {
		Model         string `json:"model"`
		Serial        string `json:"serial"`
		Firmware      string `json:"firmware"`
		CapacityBytes *int64 `json:"capacity_bytes"`
		Protocol      string `json:"protocol"`
		Transport     string `json:"transport"`
	} `json:"drive"`
	Summary struct {
		Health        string `json:"health"`
		PowerOnHours  *int64 `json:"power_on_hours"`
		PowerCycles   *int64 `json:"power_cycles"`
		TemperatureC  *int64 `json:"temperature_c"`
		Reallocated   *int64 `json:"reallocated"`
		Pending       *int64 `json:"pending"`
		Uncorrectable *int64 `json:"uncorrectable"`
	} `json:"summary"`
	Flags  []string `json:"flags"`
	Source string   `json:"source"`
	SHA256 string   `json:"sha256"`
	Links  struct {
		Page    string `json:"page"`
		Raw     string `json:"raw"`
		Drive   string `json:"drive"`
		History string `json:"history"`
	} `json:"links"`
}

// History is the report history of one drive.
type History struct {
	DriveID string `json:"drive_id"`
	URL     string `json:"url"`
	Model   string `json:"model"`
	Serial  string `json:"serial"`
	Count   int    `json:"count"`
	Reports []struct {
		ID           string   `json:"id"`
		CreatedAt    string   `json:"created_at"`
		Health       string   `json:"health"`
		PowerOnHours *int64   `json:"power_on_hours"`
		PowerCycles  *int64   `json:"power_cycles"`
		Reallocated  *int64   `json:"reallocated"`
		Flags        []string `json:"flags"`
		ReadTest     *string  `json:"read_test"`
	} `json:"reports"`
}

func (c *Client) get(ctx context.Context, path string, v any) error {
	resp, err := c.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return apiError(resp, data)
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("cloud: unexpected response: %w", err)
	}
	return nil
}

// GetReport fetches a report by its ID (HA-…).
func (c *Client) GetReport(ctx context.Context, id string) (*Report, error) {
	var r Report
	if err := c.get(ctx, "/v1/reports/"+url.PathEscape(strings.ToUpper(strings.TrimSpace(id))), &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// DriveByID fetches the history of a drive by its drive ID (HD-…).
func (c *Client) DriveByID(ctx context.Context, id string) (*History, error) {
	var h History
	if err := c.get(ctx, "/v1/drives/"+url.PathEscape(strings.ToUpper(strings.TrimSpace(id))), &h); err != nil {
		return nil, err
	}
	return &h, nil
}

// DriveByModelSerial fetches the history of a drive by model and serial number.
func (c *Client) DriveByModelSerial(ctx context.Context, model, serial string) (*History, error) {
	var h History
	q := url.Values{"model": {model}, "serial": {serial}}
	if err := c.get(ctx, "/v1/drives?"+q.Encode(), &h); err != nil {
		return nil, err
	}
	return &h, nil
}

var flagText = map[string]string{
	"power_on_hours_decreased":      "power-on hours are lower than in an earlier report – SMART data may have been reset",
	"power_cycles_decreased":        "power cycles are lower than in an earlier report – SMART data may have been reset",
	"reallocated_sectors_decreased": "reallocated sectors are lower than in an earlier report – SMART data may have been reset",
	"capacity_changed":              "capacity differs from an earlier report",
	"firmware_changed":              "firmware differs from an earlier report",
	"smart_hours_mismatch":          "SMART power-on hours are far lower than the drive's own logs show – the SMART data was probably reset",
}

// FlagText describes a flag set by the cloud; unknown flags are returned as is.
func FlagText(flag string) string {
	if t, ok := flagText[flag]; ok {
		return t
	}
	return flag
}
