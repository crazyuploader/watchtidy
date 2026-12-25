// Package httpx is a small JSON client with rate limiting and retries. Its errors
// never include the URL, because MDBList URLs contain the API key.
package httpx

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/time/rate"

	"github.com/crazyuploader/watchtidy/internal/history"
)

const (
	attempts = 4
	timeout  = 90 * time.Second
	maxWait  = 2 * time.Minute
	maxBody  = 256 << 20 // SIMKL sends a whole library in one response
)

var transport = &http.Client{
	Timeout: timeout,
	// Following a redirect could send the key or token to another host.
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// Client talks to one service. The zero value works and has no rate limit.
type Client struct {
	UserAgent string
	Limiter   *rate.Limiter
	// Pause is the delay before the first retry. It doubles each time.
	Pause time.Duration
}

// Request is a single call. Set JSON or Form, not both.
type Request struct {
	// What describes the call and starts every error message.
	What   string
	Method string
	URL    string
	JSON   any
	Form   url.Values
	Header http.Header
}

// StatusError is any response other than 200 or 201.
type StatusError struct {
	What    string
	Code    int
	Message string
	wait    time.Duration
}

func (e *StatusError) Error() string {
	if e.wait > maxWait {
		return fmt.Sprintf("%s: rate limit reached, try again in %s", e.What, e.wait)
	}
	if e.Message == "" {
		return fmt.Sprintf("%s: status %d", e.What, e.Code)
	}
	return fmt.Sprintf("%s: status %d: %s", e.What, e.Code, e.Message)
}

// RateLimited reports whether it makes sense to try again soon.
func (e *StatusError) RateLimited() bool {
	return (e.Code == http.StatusTooManyRequests || strings.EqualFold(e.Message, "rate_limit")) && e.wait <= maxWait
}

// Do sends the request and decodes the response into out, unless out is nil.
// Rate-limited calls are always retried. Other failures are only retried for GET,
// because a write may have gone through even if the response got lost.
func (c *Client) Do(ctx context.Context, r Request, out any) (http.Header, error) {
	r.Method = cmp.Or(r.Method, http.MethodGet)
	pause := cmp.Or(c.Pause, time.Second)
	for attempt := 1; ; attempt++ {
		header, err := c.once(ctx, r, out)
		if err == nil || attempt == attempts || ctx.Err() != nil {
			return header, err
		}
		wait := pause
		status, answered := errors.AsType[*StatusError](err)
		switch {
		case answered && status.RateLimited():
			wait = max(wait, status.wait)
		case r.Method != http.MethodGet, answered && status.Code < http.StatusInternalServerError:
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("%s: %w", r.What, ctx.Err())
		case <-time.After(wait):
		}
		pause *= 2
	}
}

func (c *Client) once(ctx context.Context, r Request, out any) (http.Header, error) {
	if c.Limiter != nil {
		if err := c.Limiter.Wait(ctx); err != nil {
			return nil, fmt.Errorf("%s: %w", r.What, err)
		}
	}
	req, err := c.build(ctx, r)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", r.What, withoutURL(err))
	}
	res, err := transport.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", r.What, withoutURL(err))
	}
	defer res.Body.Close() //nolint:errcheck // we only read from it
	body, err := io.ReadAll(io.LimitReader(res.Body, maxBody))
	if err != nil {
		return nil, fmt.Errorf("%s: read the response: %w", r.What, withoutURL(err))
	}
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusCreated {
		return nil, &StatusError{What: r.What, Code: res.StatusCode, Message: message(body), wait: retryAfter(res.Header)}
	}
	if out == nil {
		return res.Header, nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return nil, fmt.Errorf("%s: unexpected response: %w", r.What, err)
	}
	return res.Header, nil
}

func (c *Client) build(ctx context.Context, r Request) (*http.Request, error) {
	var body io.Reader
	var kind string
	switch {
	case r.JSON != nil:
		data, err := json.Marshal(r.JSON)
		if err != nil {
			return nil, err
		}
		body, kind = bytes.NewReader(data), "application/json"
	case r.Form != nil:
		body, kind = strings.NewReader(r.Form.Encode()), "application/x-www-form-urlencoded"
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, r.URL, body)
	if err != nil {
		return nil, err
	}
	maps.Copy(req.Header, r.Header)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.UserAgent)
	if kind != "" {
		req.Header.Set("Content-Type", kind)
	}
	return req, nil
}

func withoutURL(err error) error {
	if failed, ok := errors.AsType[*url.Error](err); ok {
		return failed.Err
	}
	return err
}

// message returns the "error" field of a response, if there is one.
func message(body []byte) string {
	var answer struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &answer) != nil {
		return ""
	}
	return history.Clean(answer.Error)
}

func retryAfter(header http.Header) time.Duration {
	seconds, err := strconv.Atoi(header.Get("Retry-After"))
	if err != nil || seconds < 0 {
		return 0
	}
	return time.Duration(seconds) * time.Second
}
