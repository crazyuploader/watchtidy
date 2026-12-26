package cli_test

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crazyuploader/watchtidy/internal/cli"
)

var (
	wrongMark  = time.Date(2025, 3, 14, 9, 30, 12, 0, time.UTC)
	importMark = time.Date(2023, 6, 1, 8, 0, 5, 0, time.UTC)
	evening    = time.Date(2024, 1, 5, 20, 0, 0, 0, time.UTC)
)

// messy returns accounts like the ones that made this program necessary. A sync marked
// Night Harbor on two services. An old import has real anime that Trakt lacks.
func messy(t *testing.T) (*world, map[string]*store) {
	t.Helper()
	w := newWorld(t)
	t.Setenv("WATCHTIDY_BULK_MIN", "5")
	stores := w.withStores(t)
	harbor, anime, lantern, daily := catalog[0], catalog[1], catalog[2], catalog[3]
	for _, s := range stores {
		s.put(harbor, 1, evening)
		s.put(daily, 1, evening.Add(time.Hour))
	}
	stores["trakt"].put(lantern, 0, evening.Add(48*time.Hour))
	stores["trakt"].put(daily, 2, time.Unix(0, 0).UTC())
	for _, name := range []string{"simkl", "mdblist"} {
		for n := 2; n <= harbor.Count; n++ {
			stores[name].put(harbor, n, wrongMark)
		}
		for n := 1; n <= anime.Count; n++ {
			stores[name].put(anime, n, importMark)
		}
	}
	return w, stores
}

// edit sets "do" in every group whose text contains one of the keys.
func edit(t *testing.T, path string, do map[string]string) {
	t.Helper()
	content, err := os.ReadFile(path) //nolint:gosec // test
	require.NoError(t, err)
	groups := strings.Split(string(content), "  - found: ")
	for i, group := range groups[1:] {
		for text, action := range do {
			if strings.Contains(group, text) {
				groups[i+1] = strings.Replace(group, "do: nothing", "do: "+action, 1)
			}
		}
	}
	require.NoError(t, os.WriteFile(path, []byte(strings.Join(groups, "  - found: ")), 0o600)) //nolint:gosec // test
}

func planned(t *testing.T, w *world, do map[string]string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "plan.yaml")
	require.Equal(t, 0, w.run("plan", "--file", path), w.err.String())
	edit(t, path, do)
	w.out.Reset()
	w.err.Reset()
	return path
}

func states(stores map[string]*store) map[string][]string {
	out := map[string][]string{}
	for name, s := range stores {
		out[name] = s.state()
	}
	return out
}

func undoFileOf(t *testing.T, w *world) string {
	t.Helper()
	match := regexp.MustCompile(`watchtidy undo (\S+)`).FindStringSubmatch(w.out.String())
	require.NotNil(t, match, w.out.String()+w.err.String())
	return match[1]
}

var everything = map[string]string{"14 Mar 2025": "remove", "1 Jun 2023": "copy", "Missing on": "copy"}

func (w *world) answer(text string) (asked *string) {
	asked = new(string)
	w.env.Ask = func(_ context.Context, question string, _ bool) (string, error) { *asked = question; return text, nil }
	return asked
}

func TestApplyThenUndo(t *testing.T) {
	w, stores := messy(t)
	before := states(stores)
	path := planned(t, w, everything)

	asked := w.answer("change 29")
	require.Equal(t, 0, w.run("apply", path), w.out.String()+w.err.String())
	assert.Equal(t, `Type "change 29" to go on: `, *asked)
	text := w.out.String()
	for _, line := range []string{
		"Add to Trakt: 5 episodes of 1 show", "Add to SIMKL: 1 film", "Add to MDBList: 1 film",
		"Remove from SIMKL: 11 episodes of 1 show", "Remove from MDBList: 11 episodes of 1 show",
		"Not added to Trakt: 5 plays, there already", "Not added to SIMKL: 1 play, no date", "Not added to MDBList: 1 play, no date",
		"Changed 29 plays.",
	} {
		assert.Contains(t, text, line)
	}
	after := states(stores)
	assert.Len(t, after["trakt"], 4+5)
	for _, name := range []string{"simkl", "mdblist"} {
		assert.NotContains(t, strings.Join(after[name], "\n"), "2025-03-14", "the wrong mark is gone")
		assert.Contains(t, after[name], "Night Harbor 1 2024-01-05 20:00", "the real play is still there")
		assert.Len(t, after[name], 2+5+1)
	}

	undo := undoFileOf(t, w)
	info, err := os.Stat(undo)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	assert.Equal(t, filepath.Dir(path), filepath.Dir(undo))

	w.out.Reset()
	require.Equal(t, 0, w.run("check"), w.err.String())
	assert.NotContains(t, w.out.String(), "Suspect")

	w.out.Reset()
	w.answer("change 29")
	require.Equal(t, 0, w.run("undo", undo), w.out.String()+w.err.String())
	assert.Equal(t, before, states(stores), "undo has to bring everything back")
}

// An episode can be in two bulk marks. Undo has to bring one back although the other is
// still there.
func TestUndoBringsBackASecondPlay(t *testing.T) {
	w, stores := messy(t)
	for n := 2; n <= 7; n++ {
		stores["mdblist"].put(catalog[0], n, importMark)
	}
	before := states(stores)
	path := planned(t, w, map[string]string{"14 Mar 2025": "remove"})
	require.Equal(t, 0, w.run("apply", "--yes", path), w.err.String())
	undo := undoFileOf(t, w)
	require.Equal(t, 0, w.run("undo", "--yes", undo), w.err.String())
	assert.Equal(t, before, states(stores))
}

func TestApplyTwiceChangesNothingMore(t *testing.T) {
	w, stores := messy(t)
	path := planned(t, w, everything)
	require.Equal(t, 0, w.run("apply", "--yes", path), w.err.String())
	after := states(stores)
	w.out.Reset()
	require.Equal(t, 0, w.run("apply", "--yes", path), w.err.String())
	assert.Contains(t, w.out.String(), "There is nothing left to change.")
	assert.Equal(t, after, states(stores))
}

func TestApplyChangesNothingWithoutAYes(t *testing.T) {
	w, stores := messy(t)
	before := states(stores)
	path := planned(t, w, everything)

	require.Equal(t, 0, w.run("apply", "-n", path), w.err.String())
	assert.Contains(t, w.out.String(), "This was a dry run, so nothing was changed.")
	require.Equal(t, 1, w.run("apply", path))
	assert.Contains(t, w.err.String(), "use --yes")
	for _, text := range []string{"", "y", "yes", "change 28"} {
		w.answer(text)
		require.Equal(t, 1, w.run("apply", path))
		assert.Contains(t, w.err.String(), "you didn't confirm")
	}
	assert.Equal(t, before, states(stores))
	files, err := os.ReadDir(filepath.Dir(path))
	require.NoError(t, err)
	assert.Len(t, files, 1, "no undo file for nothing")
}

func TestApplyWaitsForTrakt(t *testing.T) {
	w, stores := messy(t)
	path := planned(t, w, map[string]string{"1 Jun 2023": "copy"})
	stores["trakt"].slow = 2
	require.Equal(t, 0, w.run("apply", "--yes", path), w.err.String())
	assert.Contains(t, w.err.String(), "Trakt doesn't show the whole change yet. Waiting.")
	assert.Contains(t, w.out.String(), "Changed 5 plays.")
}

func TestApplyStopsAfterAnError(t *testing.T) {
	w, stores := messy(t)
	before := states(stores)
	path := planned(t, w, map[string]string{"14 Mar 2025": "remove"})
	stores["mdblist"].fail = 2
	require.Equal(t, 1, w.run("apply", "--yes", path))
	assert.Contains(t, w.err.String(), "Error: stopped: removing from MDBList: status 502")
	assert.EqualValues(t, 3, w.revoked.Load(), "two for the plan, and SIMKL for this")

	undo := undoFileOf(t, w)
	require.Equal(t, 0, w.run("undo", "--yes", undo), w.err.String())
	assert.Equal(t, before, states(stores))
}

func TestApplyWarnsAboutWhatUndoCannotDo(t *testing.T) {
	w, stores := messy(t)
	stores["simkl"].put(catalog[2], 0, wrongMark)
	stores["trakt"].plays = stores["trakt"].plays[:2] // no film there
	path := planned(t, w, map[string]string{"14 Mar 2025": "remove"})
	require.Equal(t, 0, w.run("apply", "-n", path), w.err.String())
	assert.Contains(t, w.out.String(), "Warning: SIMKL deletes the whole entry of a film, with its rating")
}

// What the user watches while the program waits for an answer has to survive.
func TestApplyLeavesWhatWasWatchedDuringTheQuestion(t *testing.T) {
	w, stores := messy(t)
	path := planned(t, w, map[string]string{"14 Mar 2025": "remove"})
	today := time.Date(2026, 1, 2, 21, 0, 0, 0, time.UTC)
	w.env.Ask = func(context.Context, string, bool) (string, error) {
		for i, p := range stores["simkl"].plays {
			if p.title == catalog[0] && p.episode == 2 {
				stores["simkl"].plays[i].at = today
			}
		}
		return "change 22", nil
	}
	require.Equal(t, 0, w.run("apply", path), w.err.String())
	assert.Contains(t, w.out.String(), "Changed 21 plays.")
	assert.Contains(t, w.out.String(), "Not removed from SIMKL: 1 play, changed since the preview")
	assert.Contains(t, stores["simkl"].state(), "Night Harbor 2 2026-01-02 21:00")
}

func TestApplyInterrupted(t *testing.T) {
	w, stores := messy(t)
	before := states(stores)
	path := planned(t, w, map[string]string{"1 Jun 2023": "copy"})
	ctx, cancel := context.WithCancel(t.Context())
	stores["trakt"].slow, stores["trakt"].onWrite = 1000, cancel
	assert.Equal(t, 130, cli.Run(ctx, w.env, []string{"apply", "--yes", path}))
	assert.Contains(t, w.out.String(), "1 play may have changed as well")
	require.NotEqual(t, before, states(stores))

	stores["trakt"].slow, stores["trakt"].lag, stores["trakt"].onWrite = 0, 0, nil
	require.Equal(t, 0, w.run("undo", "--yes", undoFileOf(t, w)), w.err.String())
	assert.Equal(t, before, states(stores))
}

func TestApplyRejects(t *testing.T) {
	w, _ := messy(t)
	path := planned(t, w, nil)
	for name, test := range map[string]struct {
		args []string
		want string
		code int
	}{
		"nothing selected":   {[]string{"apply", path}, "nothing is selected in", 1},
		"no file":            {[]string{"apply", "/does/not/exist"}, "open the plan", 1},
		"a plan as undo":     {[]string{"undo", path}, "is a plan and not an undo file", 1},
		"undo without file":  {[]string{"undo"}, "accepts 1 arg", 2},
		"two plans":          {[]string{"apply", "a", "b"}, "accepts at most 1 arg", 2},
		"flags of the check": {[]string{"apply", "--primary", "simkl"}, "unknown flag", 2},
	} {
		t.Run(name, func(t *testing.T) {
			w.err.Reset()
			w.opened = nil
			assert.Equal(t, test.code, w.run(test.args...))
			assert.Contains(t, w.err.String(), test.want)
			assert.Empty(t, w.opened)
		})
	}
	undo := filepath.Join(t.TempDir(), "u.yaml")
	require.NoError(t, os.WriteFile(undo, []byte("version: 2\nundo: true\ngroups: []\n"), 0o600))
	w.err.Reset()
	assert.Equal(t, 1, w.run("apply", undo))
	assert.Contains(t, w.err.String(), "is an undo file. Use: watchtidy undo")
}

func TestApplyOnlySignsInWhereItChangesSomething(t *testing.T) {
	w, _ := messy(t)
	path := planned(t, w, map[string]string{"Missing on MDBList": "copy"})
	w.opened = nil
	require.Equal(t, 0, w.run("apply", "--yes", path), w.err.String())
	assert.Empty(t, w.opened, "MDBList has no sign-in, and nothing else changes")
}
