package httpx_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crazyuploader/watchtidy/internal/httpx"
)

const secret = "very-secret-key"

func serve(t *testing.T, handler http.HandlerFunc) (*httpx.Client, string) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return &httpx.Client{UserAgent: "watchtidy/test", Pause: time.Millisecond}, server.URL
}

func TestDo(t *testing.T) {
	t.Parallel()

	t.Run("sends json and reads json", func(t *testing.T) {
		t.Parallel()
		client, base := serve(t, func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			assert.JSONEq(t, `{"a":1}`, string(body))
			assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
			assert.Equal(t, "watchtidy/test", r.UserAgent())
			assert.Equal(t, "yes", r.Header.Get("X-Extra"))
			w.Header().Set("X-Answer", "42")
			_, _ = io.WriteString(w, `{"b":2}`)
		})
		var out struct{ B int }
		header, err := client.Do(t.Context(), httpx.Request{
			What: "test", Method: http.MethodPost, URL: base, JSON: map[string]int{"a": 1}, Header: http.Header{"X-Extra": {"yes"}},
		}, &out)
		require.NoError(t, err)
		assert.Equal(t, 2, out.B)
		assert.Equal(t, "42", header.Get("X-Answer"))
	})

	t.Run("sends a form", func(t *testing.T) {
		t.Parallel()
		client, base := serve(t, func(_ http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "x y", r.PostFormValue("scope"))
		})
		_, err := client.Do(t.Context(), httpx.Request{Method: http.MethodPost, URL: base, Form: url.Values{"scope": {"x y"}}}, nil)
		require.NoError(t, err)
	})

	t.Run("never follows a redirect, because it would pass the key on", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int32
		client, base := serve(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		})
		_, err := client.Do(t.Context(), httpx.Request{What: "reading", URL: base}, nil)
		var status *httpx.StatusError
		require.ErrorAs(t, err, &status)
		assert.Equal(t, http.StatusFound, status.Code)
		assert.EqualValues(t, 1, calls.Load())
	})
}

func TestDoRetries(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		method    string
		code      int
		body      string
		wantCalls int32
		wantErr   bool
	}{
		{name: "a read after a server error", method: http.MethodGet, code: 502, wantCalls: 2},
		{name: "a read after a refusal", method: http.MethodGet, code: 429, wantCalls: 2},
		{name: "a write after a refusal, which changed nothing", method: http.MethodPost, code: 429, wantCalls: 2},
		{name: "a write after the limit answer of SIMKL", method: http.MethodPost, code: 400, body: `{"error":"RATE_LIMIT"}`, wantCalls: 2},
		{name: "not a write after a server error, because it may be done", method: http.MethodPost, code: 502, wantCalls: 1, wantErr: true},
		{name: "not a wrong key", method: http.MethodGet, code: 401, wantCalls: 1, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			client, base := serve(t, func(w http.ResponseWriter, _ *http.Request) {
				if calls.Add(1) == 1 {
					w.WriteHeader(tt.code)
					_, _ = io.WriteString(w, tt.body)
				}
			})
			_, err := client.Do(t.Context(), httpx.Request{What: "x", Method: tt.method, URL: base}, nil)
			assert.Equal(t, tt.wantErr, err != nil)
			assert.Equal(t, tt.wantCalls, calls.Load())
		})
	}

	t.Run("gives up in the end", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int32
		client, base := serve(t, func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
		})
		_, err := client.Do(t.Context(), httpx.Request{What: "reading", URL: base}, nil)
		require.EqualError(t, err, "reading: status 503")
		assert.EqualValues(t, 4, calls.Load())
	})

	t.Run("does not wait for hours when a daily limit is used up", func(t *testing.T) {
		t.Parallel()
		client, base := serve(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "7200")
			w.WriteHeader(http.StatusTooManyRequests)
		})
		_, err := client.Do(t.Context(), httpx.Request{What: "reading", URL: base}, nil)
		require.EqualError(t, err, "reading: rate limit reached, try again in 2h0m0s")
	})

	t.Run("stops when the user stops", func(t *testing.T) {
		t.Parallel()
		client, base := serve(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "30")
			w.WriteHeader(http.StatusTooManyRequests)
		})
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		_, err := client.Do(ctx, httpx.Request{What: "reading", URL: base}, nil)
		require.ErrorIs(t, err, context.DeadlineExceeded)
	})
}

func TestDoErrorsHoldNoSecrets(t *testing.T) {
	t.Parallel()
	client, base := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/broken" {
			_, _ = io.WriteString(w, "<html>")
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":"Invalid API key!"}`)
	})
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()

	for name, target := range map[string]string{
		"refused": base, "not json": base + "/broken", "no connection": closed.URL, "bad address": "http://[::1",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var out struct{}
			_, err := client.Do(t.Context(), httpx.Request{What: "reading", URL: target + "?apikey=" + secret}, &out)
			require.ErrorContains(t, err, "reading: ")
			assert.NotContains(t, err.Error(), secret)
		})
	}
	_, err := client.Do(t.Context(), httpx.Request{What: "reading", URL: base}, nil)
	require.EqualError(t, err, "reading: status 401: Invalid API key!")
}
