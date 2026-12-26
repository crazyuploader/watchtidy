package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crazyuploader/watchtidy/internal/audit"
	"github.com/crazyuploader/watchtidy/internal/cli"
	"github.com/crazyuploader/watchtidy/internal/history"
	"github.com/crazyuploader/watchtidy/internal/service"
)

// world is a set of fake services, with one bulk mark on SIMKL.
type world struct {
	env      cli.Env
	out, err bytes.Buffer
	opened   []string
	revoked  atomic.Int32
	mdblist  int
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{mdblist: http.StatusOK}
	reply := func(body string) http.HandlerFunc {
		return func(rw http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(rw, body) }
	}
	revoke := func(http.ResponseWriter, *http.Request) { w.revoked.Add(1) }
	server := func(routes map[string]http.HandlerFunc) string {
		mux := http.NewServeMux()
		for pattern, handler := range routes {
			mux.HandleFunc(pattern, handler)
		}
		s := httptest.NewServer(mux)
		t.Cleanup(s.Close)
		return s.URL
	}
	var episodes []string
	for n := 1; n <= 12; n++ {
		episodes = append(episodes, fmt.Sprintf(`{"number":%d,"watched_at":"2025-03-14T09:30:12Z","tmdb":{"season":1,"episode":%d}}`, n, n))
	}
	const show = `{"title":"Night Harbor","year":2019,"ids":{"tmdb":7}}`
	w.env = cli.Env{
		Out: &w.out, Err: &w.err, In: strings.NewReader(""), Location: time.UTC, Second: time.Millisecond,
		Open: func(_ context.Context, url string) error { w.opened = append(w.opened, url); return nil },
		Endpoints: map[string]string{
			"trakt": server(map[string]http.HandlerFunc{
				"POST /oauth/device/code":  reply(`{"device_code":"d","user_code":"TRAKT123","verification_url":"https://trakt.tv/activate","expires_in":600,"interval":1}`),
				"POST /oauth/device/token": reply(`{"access_token":"t"}`),
				"POST /oauth/revoke":       revoke,
				"GET /sync/history": reply(`[{"id":1,"type":"episode","watched_at":"2024-01-01T10:00:00.000Z",
					"episode":{"season":1,"number":1,"ids":{"trakt":1}},"show":` + show + `}]`),
			}),
			"simkl": server(map[string]http.HandlerFunc{
				"POST /oauth2/device": reply(`{"device_code":"d","user_code":"SIMK-L123","verification_uri_complete":"https://simkl.com/pin?user_code=SIMK-L123","expires_in":600,"interval":1}`),
				"POST /oauth2/token":  reply(`{"access_token":"s","scope":"media:read"}`),
				"POST /oauth2/revoke": revoke,
				"GET /sync/all-items/shows": reply(`{"shows":[{"status":"completed","show":` + show +
					`,"seasons":[{"number":1,"episodes":[` + strings.Join(episodes, ",") + `]}]}]}`),
				"GET /sync/all-items/anime":  reply(`null`),
				"GET /sync/all-items/movies": reply(`null`),
			}),
			"mdblist": server(map[string]http.HandlerFunc{
				"GET /sync/watched": func(rw http.ResponseWriter, r *http.Request) {
					rw.WriteHeader(w.mdblist)
					if r.URL.Query().Get("mediatype") == "episode" {
						_, _ = io.WriteString(rw, `{"episodes":[{"play_id":1,"watched_at":"2024-01-01T10:00:00.000Z","episode":{"season":1,"number":1,"show":`+show+`}}]}`)
					} else {
						_, _ = io.WriteString(rw, `{"movies":[]}`)
					}
				},
			}),
		},
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("WATCHTIDY_TRAKT_CLIENT_ID", "cid")
	t.Setenv("WATCHTIDY_SIMKL_CLIENT_ID", "cid")
	t.Setenv("WATCHTIDY_MDBLIST_API_KEY", "secret-key")
	return w
}

func (w *world) run(args ...string) int { return cli.Run(context.Background(), w.env, args) }

func TestCheckText(t *testing.T) {
	w := newWorld(t)
	require.Equal(t, 0, w.run("check"), w.err.String())
	assert.Equal(t, `Trakt (primary)  1 episode, 0 films, 1 play

SIMKL  12 episodes, 0 films, 12 plays
  1 bulk mark
        12  on 14 Mar 2025 09:30, 1 title
  Suspect: not on Trakt, and only marked in bulk: 11 episodes of 1 show
        11  Night Harbor (2019)

MDBList  1 episode, 0 films, 1 play
  Has the same films and episodes as Trakt.
`, w.out.String())
	assert.Contains(t, w.err.String(), "TRAKT123")
	assert.Equal(t, []string{"https://trakt.tv/activate", "https://simkl.com/pin?user_code=SIMK-L123"}, w.opened)
	assert.EqualValues(t, 2, w.revoked.Load(), "both sign-ins must end")
}

func TestCheckJSONKeepsStdoutClean(t *testing.T) {
	w := newWorld(t)
	require.Equal(t, 0, w.run("check", "--output", "json", "--no-browser", "--services", "simkl,trakt"), w.err.String())
	var got audit.Report
	require.NoError(t, json.Unmarshal(w.out.Bytes(), &got))
	require.Len(t, got.Services, 2)
	assert.Equal(t, "Trakt", got.Services[0].Name)
	assert.Len(t, got.Services[1].Suspect, 11)
	assert.Empty(t, w.opened)
}

func TestCheckWithAnotherPrimary(t *testing.T) {
	w := newWorld(t)
	require.Equal(t, 0, w.run("check", "--primary", "simkl", "--services", "simkl,mdblist"), w.err.String())
	assert.Contains(t, w.out.String(), "SIMKL (primary)")
	assert.Contains(t, w.out.String(), "Only on SIMKL: 11 episodes of 1 show")
}

func TestCheckFailureStillSignsOut(t *testing.T) {
	w := newWorld(t)
	w.mdblist = http.StatusUnauthorized
	require.Equal(t, 1, w.run("check"))
	assert.Contains(t, w.err.String(), "Error: reading MDBList: status 401")
	assert.NotContains(t, w.err.String()+w.out.String(), "secret-key")
	assert.Empty(t, w.out.String(), "half a report would mislead")
	assert.EqualValues(t, 2, w.revoked.Load())
}

func TestCheckNeedsCredentials(t *testing.T) {
	w := newWorld(t)
	t.Setenv("WATCHTIDY_MDBLIST_API_KEY", "")
	require.Equal(t, 1, w.run("check"))
	assert.Contains(t, w.err.String(), "WATCHTIDY_MDBLIST_API_KEY")
	assert.Contains(t, w.err.String(), "https://mdblist.com/preferences")
	assert.Empty(t, w.opened, "it must ask for everything before the first sign-in")

	w.env.Ask = func(_ context.Context, question string, secret bool) (string, error) {
		assert.Contains(t, question, "MDBList API key")
		assert.True(t, secret)
		return " typed-key ", nil
	}
	require.Equal(t, 0, w.run("check"), w.err.String())
	w.env.Ask = func(context.Context, string, bool) (string, error) { return "", nil }
	require.Equal(t, 1, w.run("check"))
	w.env.Ask = func(context.Context, string, bool) (string, error) { return "", errors.New("closed") }
	require.Equal(t, 1, w.run("check"))
}

func TestCheckTUI(t *testing.T) {
	w := newWorld(t)
	require.Equal(t, 1, w.run("check", "--tui"))
	assert.Contains(t, w.err.String(), "--tui needs a terminal")
	assert.Empty(t, w.opened)

	var shown audit.Report
	w.env.Browse = func(_ context.Context, r audit.Report) error { shown = r; return nil }
	require.Equal(t, 0, w.run("check", "--tui"), w.err.String())
	assert.Len(t, shown.Services, 3)
	assert.Empty(t, w.out.String())
}

func TestOneStuckSignOutDoesNotBlockTheOther(t *testing.T) {
	w := newWorld(t)
	target, err := url.Parse(w.env.Endpoints["trakt"])
	require.NoError(t, err)
	proxy := httputil.NewSingleHostReverseProxy(target)
	stuck := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth/revoke" {
			proxy.ServeHTTP(rw, r)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body) // only then does the server notice that the client is gone
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	t.Cleanup(stuck.Close)
	w.env.Endpoints["trakt"] = stuck.URL
	w.env.SignOutTime = 200 * time.Millisecond
	require.Equal(t, 0, w.run("check"), w.err.String())
	assert.EqualValues(t, 1, w.revoked.Load(), "SIMKL")
	assert.Contains(t, w.err.String(), "Warning: Trakt sign-out")
}

func TestApprovalCannotChangeTheTerminal(t *testing.T) {
	w := newWorld(t)
	evil := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(rw, `{"device_code":"d","user_code":"A\u001b[2K","verification_url":"https://x/\u001b]52;","expires_in":1,"interval":1}`)
	}))
	t.Cleanup(evil.Close)
	w.env.Endpoints["trakt"] = evil.URL
	require.Equal(t, 1, w.run("check"))
	assert.NotContains(t, w.err.String(), "\x1b")
	assert.Contains(t, w.err.String(), "https://x/]52; and enter A[2K")
}

func TestPlan(t *testing.T) {
	w := newWorld(t)
	path := filepath.Join(t.TempDir(), "plan.yaml")
	require.Equal(t, 0, w.run("plan", "--file", path), w.err.String())
	assert.Equal(t, "Wrote 1 group of changes to "+path+". Nothing is selected yet.\n"+
		"Open the file and set \"do\" for each group that you want to change. Then run: watchtidy apply "+path+"\n", w.out.String())
	content, err := os.ReadFile(path) //nolint:gosec // test
	require.NoError(t, err)
	assert.Contains(t, string(content), "do: nothing")
	assert.Contains(t, string(content), "S01E12")
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm(), "it is a private history")
	assert.EqualValues(t, 2, w.revoked.Load())
}

func TestPlanNeverOverwrites(t *testing.T) {
	w := newWorld(t)
	path := filepath.Join(t.TempDir(), "plan.yaml")
	require.NoError(t, os.WriteFile(path, []byte("my edits"), 0o600))
	require.Equal(t, 1, w.run("plan", "--file", path))
	assert.Contains(t, w.err.String(), "already exists")
	assert.Empty(t, w.opened, "it must say so before the user signs in")
	content, err := os.ReadFile(path) //nolint:gosec // test
	require.NoError(t, err)
	assert.Equal(t, "my edits", string(content))
}

func TestPlanFromAReport(t *testing.T) {
	w := newWorld(t)
	folder := t.TempDir()
	require.Equal(t, 0, w.run("check", "-o", "json"), w.err.String())
	saved := filepath.Join(folder, "report.json")
	require.NoError(t, os.WriteFile(saved, w.out.Bytes(), 0o600))
	require.Equal(t, 0, w.run("plan", "--file", filepath.Join(folder, "live.yaml")), w.err.String())

	w.opened = nil
	require.Equal(t, 0, w.run("plan", "--from", saved, "--file", filepath.Join(folder, "saved.yaml")), w.err.String())
	assert.Empty(t, w.opened)
	live, err := os.ReadFile(filepath.Join(folder, "live.yaml")) //nolint:gosec // test
	require.NoError(t, err)
	fromFile, err := os.ReadFile(filepath.Join(folder, "saved.yaml")) //nolint:gosec // test
	require.NoError(t, err)
	assert.Equal(t, string(live), string(fromFile))
}

func TestPlanRejectsOtherFiles(t *testing.T) {
	for name, content := range map[string]string{
		"not json": "hello", "something else": `{"a":1}`, "empty": `{}`, "nothing": "",
		"an older report":      `{"primary":"Trakt","services":[{"name":"Trakt"},{"name":"SIMKL","suspect":[{"kind":"film","dates":["2025-01-01T00:00:00Z"]}]}]}`,
		"a report from v0.2.0": `{"primary":"Trakt","services":[{"name":"Trakt"}]}`,
		"a wrong primary":      `{"version":2,"primary":"Trakt","services":[{"name":"SIMKL"}]}`,
		"two reports":          `{"version":2,"primary":"Trakt","services":[{"name":"Trakt"}]} {}`,
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			path := filepath.Join(t.TempDir(), "r.json")
			require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
			plan := filepath.Join(t.TempDir(), "plan.yaml")
			require.Equal(t, 1, w.run("plan", "--from", path, "--file", plan))
			assert.Contains(t, w.err.String(), "is not a report from this version of watchtidy")
			assert.NoFileExists(t, plan)
		})
	}
	w := newWorld(t)
	require.Equal(t, 1, w.run("plan", "--from", "/does/not/exist.json", "--file", filepath.Join(t.TempDir(), "p.yaml")))
	require.Equal(t, 2, w.run("plan", "--from", "r.json", "--primary", "simkl"), "the report has its own primary")
}

func TestPlanWithoutDifferences(t *testing.T) {
	w := newWorld(t)
	path := filepath.Join(t.TempDir(), "plan.yaml")
	require.Equal(t, 0, w.run("plan", "--services", "trakt,mdblist", "--file", path), w.err.String())
	assert.Equal(t, "Your services agree, so there is nothing to plan.\n", w.out.String())
	assert.NoFileExists(t, path)
}

func TestABrowserThatDoesNotOpenIsNoError(t *testing.T) {
	w := newWorld(t)
	w.env.Open = func(context.Context, string) error { return errors.New("no display") }
	require.Equal(t, 0, w.run("check"), w.err.String())
	assert.Contains(t, w.err.String(), "https://trakt.tv/activate")
}

func TestUsageErrors(t *testing.T) {
	for name, args := range map[string][]string{
		"unknown command": {"sync"}, "unknown flag": {"check", "--force"}, "an argument": {"check", "trakt"},
		"unknown output": {"check", "--output", "xml"}, "two outputs": {"check", "--tui", "--output", "json"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			assert.Equal(t, 2, w.run(args...), w.err.String())
			assert.Contains(t, w.err.String(), "Error: ")
			assert.Empty(t, w.opened)
		})
	}
}

func TestInterrupt(t *testing.T) {
	w := newWorld(t)
	ctx, cancel := context.WithCancel(t.Context())
	w.env.Open = func(_ context.Context, url string) error {
		if strings.Contains(url, "simkl") { // Trakt is signed in by now
			cancel()
		}
		return nil
	}
	assert.Equal(t, 130, cli.Run(ctx, w.env, []string{"check"}))
	assert.Contains(t, w.err.String(), "Stopped.")
	assert.EqualValues(t, 1, w.revoked.Load(), "the sign-in that worked must still end")
}

func TestSignalsHaveTheirOwnExitCode(t *testing.T) {
	w := newWorld(t)
	ctx, cancel := context.WithCancelCause(t.Context())
	w.env.Open = func(context.Context, string) error { cancel(cli.Signal(syscall.SIGTERM)); return nil }
	assert.Equal(t, 143, cli.Run(ctx, w.env, []string{"check"}))

	w = newWorld(t)
	w.env.Browse = func(context.Context, audit.Report) error { return context.Canceled }
	assert.Equal(t, 130, w.run("check", "--tui"), "ctrl+c is a key in the full-screen view")
}

func TestACrashWhileReadingStillSignsOut(t *testing.T) {
	w := newWorld(t)
	w.env.Wrap = func(a service.Account) service.Account { return crashing{a} }
	require.Equal(t, 1, w.run("check"))
	assert.Contains(t, w.err.String(), "internal error")
	assert.EqualValues(t, 2, w.revoked.Load())
}

type crashing struct{ service.Account }

func (crashing) Read(context.Context) (history.Library, error) { panic("boom") }

func TestConfigFile(t *testing.T) {
	w := newWorld(t)
	path := filepath.Join(t.TempDir(), "c.yaml")
	require.NoError(t, os.WriteFile(path, []byte("services: [trakt, mdblist]\n"), 0o600))
	require.Equal(t, 0, w.run("check", "--config", path), w.err.String())
	assert.NotContains(t, w.out.String(), "SIMKL")
}

func TestVersion(t *testing.T) {
	w := newWorld(t)
	w.env.Version = "1.2.3"
	require.Equal(t, 0, w.run("--version"))
	assert.Equal(t, "watchtidy 1.2.3\n", w.out.String())
}
