package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Logged-out pages expect a browser.
const browserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.0.0 Safari/537.36"

// API tokens can occur in headers, query strings and even the request path.
// Never follow redirects or log an upstream URL, headers or free-form body text.
var client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}}

type httpFailure struct {
	status int
	delay  time.Duration
	reason string // Short machine code from the error body, never free text.
}

func (e *httpFailure) Error() string {
	if e.reason != "" {
		return fmt.Sprintf("HTTP %d %s", e.status, e.reason)
	}
	return fmt.Sprintf("HTTP %d", e.status)
}

func statusCode(err error) int {
	var e *httpFailure
	if errors.As(err, &e) {
		return e.status
	}
	return 0
}

func retryDelay(err error) time.Duration {
	var e *httpFailure
	if errors.As(err, &e) {
		return e.delay
	}
	return 0
}

func failureReason(err error) string {
	var e *httpFailure
	if errors.As(err, &e) {
		return e.reason
	}
	return ""
}

// Weir names a refusal in error.details.reason (free_capacity) or
// error.code. Accept only a short machine code.
var failureCode = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)

func responseError(res *http.Response) error {
	e := &httpFailure{status: res.StatusCode}
	retry := res.Header.Get("Retry-After")
	if n, err := strconv.ParseUint(retry, 10, 32); err == nil {
		e.delay = time.Duration(n) * time.Second
	} else if until, err := http.ParseTime(retry); err == nil {
		e.delay = time.Until(until)
	}
	// Telegram may give its wait only in parameters.retry_after.
	var body struct {
		Error      json.RawMessage
		Parameters struct {
			Retry uint32 `json:"retry_after"`
		}
	}
	if json.NewDecoder(io.LimitReader(res.Body, 8192)).Decode(&body) == nil {
		var weir struct {
			Code    string
			Details struct{ Reason string }
		}
		if json.Unmarshal(body.Error, &weir) == nil {
			if reason := cmp.Or(weir.Details.Reason, weir.Code); failureCode.MatchString(reason) {
				e.reason = reason
			}
		}
	}
	if e.status == http.StatusTooManyRequests && e.delay <= 0 {
		e.delay = 15 * time.Minute
		if body.Parameters.Retry > 0 {
			e.delay = time.Duration(body.Parameters.Retry) * time.Second
		}
	}
	return e
}

func fetch(ctx context.Context, method, endpoint string, headers http.Header, body io.Reader, read func(io.Reader) error) error {
	timeout := 10 * time.Second
	switch {
	case strings.HasSuffix(endpoint, "/getUpdates"):
		timeout = 35 * time.Second
	case endpoint == weirUsageURL:
		// During a provider outage the usage endpoint can take 30s to
		// return its 503 and Retry-After. Never search without that check.
		timeout = 35 * time.Second
	case strings.HasSuffix(endpoint, "/v1/x/search"):
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return errors.New("alamat API tidak valid")
	}
	if headers != nil {
		req.Header = headers
	}
	res, err := client.Do(req)
	if err != nil {
		var dns *net.DNSError
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.As(err, &dns) {
			return errors.New("DNS gagal")
		}
		return errors.New("koneksi HTTP gagal")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return responseError(res)
	}
	// Bound the *decompressed* response, including chunked transfers.
	r := &io.LimitedReader{R: res.Body, N: (4 << 20) + 1}
	err = read(r)
	if r.N == 0 {
		return errors.New("respons melebihi 4 MiB")
	}
	return err
}

func request(ctx context.Context, method, endpoint string, headers http.Header, body io.Reader, dst any) error {
	return fetch(ctx, method, endpoint, headers, body, func(r io.Reader) error {
		d := json.NewDecoder(r)
		if d.Decode(dst) != nil {
			return errors.New("respons JSON tidak sesuai")
		}
		if _, err := d.Token(); err != io.EOF {
			return errors.New("respons JSON tidak sesuai")
		}
		return nil
	})
}

func getJSON(ctx context.Context, endpoint string, dst any) error {
	return request(ctx, http.MethodGet, endpoint, nil, nil, dst)
}

func postJSON(ctx context.Context, endpoint string, headers http.Header, body, dst any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return errors.New("permintaan JSON tidak valid")
	}
	if headers == nil {
		headers = make(http.Header)
	} else {
		headers = headers.Clone()
	}
	headers.Set("Content-Type", "application/json")
	return request(ctx, http.MethodPost, endpoint, headers, bytes.NewReader(data), dst)
}
