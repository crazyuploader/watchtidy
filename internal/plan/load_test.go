package plan_test

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crazyuploader/watchtidy/internal/history"
	"github.com/crazyuploader/watchtidy/internal/plan"
)

func TestLoadReadsWhatWriteWrote(t *testing.T) {
	t.Parallel()
	written := plan.New(sample(), time.UTC)
	for i, action := range []plan.Action{plan.Copy, plan.Remove, plan.Nothing, plan.Copy} {
		written.Groups[i].Do = action
	}
	var out bytes.Buffer
	require.NoError(t, written.Write(&out))
	got, err := plan.Load(&out)
	require.NoError(t, err)
	assert.Equal(t, written, got)

	changes := got.Changes()
	require.Len(t, changes, 10+11+1)
	assert.Equal(t, "Trakt", changes[0].Service)
	assert.Equal(t, "SIMKL", changes[0].Source)
	assert.Equal(t, plan.Copy, changes[0].Do)
	assert.Equal(t, "SIMKL", changes[10].Service)
	assert.Equal(t, plan.Remove, changes[10].Do)
	own := changes[19].Play
	assert.Equal(t, history.Number{Season: 1, Episode: 2, Own: true}, own.Number)
	assert.Equal(t, history.Number{Season: 1, Episode: 2}, own.Native)
	assert.Equal(t, history.Number{Season: 1, Episode: 1}, changes[10].Play.Native, "SIMKL needs it, even if the file leaves it out")
	film := changes[21]
	assert.Equal(t, "SIMKL", film.Service)
	assert.Equal(t, history.Film, film.Play.Kind)
	assert.True(t, film.Play.At.IsZero())
}

const valid = `version: 2
groups:
  - found: x
    found_on: SIMKL
    not_on: Trakt
    do: remove # a comment
    titles:
      - show: Night Harbor (2019)
        ids: {simkl: 1}
        plays:
          - {episode: S01E01, date: 2025-03-14T09:30:12Z}
`

func TestLoadAcceptsEdits(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]time.Time{
		"unknown": {}, "'2025-03-14T09:30:12Z'": bulk, "2025-03-14": bulk.Truncate(24 * time.Hour),
		"2025-03-14 09:30": bulk.Truncate(time.Minute), "2025-03-14T15:00:12+05:30": bulk,
	} {
		got, err := plan.Load(strings.NewReader(strings.Replace(valid, "2025-03-14T09:30:12Z", text, 1)))
		require.NoError(t, err, text)
		assert.Equal(t, want, got.Changes()[0].Play.At, text)
	}
	got, err := plan.Load(strings.NewReader("version: 2\ngroups: []\n"))
	require.NoError(t, err)
	assert.Empty(t, got.Changes())
}

func TestLoadRejects(t *testing.T) {
	t.Parallel()
	tests := map[string][3]string{ // what to replace, with what, and the error
		"another action":          {"do: remove", "do: delete", `do is "delete", use nothing, remove or copy`},
		"no action":               {"    do: remove # a comment\n", "", `do is ""`},
		"another service":         {"found_on: SIMKL", "found_on: Plex", `found_on is "Plex"`},
		"no service":              {"    not_on: Trakt\n", "", `not_on is ""`},
		"the same service":        {"not_on: Trakt", "not_on: SIMKL", "the same service"},
		"a spelling mistake":      {"episode:", "episod:", "field episod not found"},
		"a broken number":         {"S01E01", "S1", `"S1" is not an episode number`},
		"a huge number":           {"S01E01", "S01E99999999999999999999", "is not an episode number"},
		"no number":               {"episode: S01E01, ", "", "no episode number"},
		"a broken date":           {"2025-03-14T09:30:12Z", "yesterday", `line 11: "yesterday" is not a date`},
		"no date":                 {", date: 2025-03-14T09:30:12Z", "", "a play has no date"},
		"a future date":           {"2025-", "2925-", "in the future"},
		"no ids":                  {"{simkl: 1}", "{}", "has no ids"},
		"a film with an episode":  {"show:", "film:", "a film can't have an episode number"},
		"both a film and a show":  {"show: N", "film: X\n        show: N", "either show or film"},
		"no plays":                {"\n          - {episode: S01E01, date: 2025-03-14T09:30:12Z}", " []", "Delete the whole title"},
		"a plan from v0.2.0":      {"version: 2", "version: 1", "Make a new one with: watchtidy plan"},
		"two documents":           {"version: 2", "version: 2\n---\nversion: 2", "more than one document"},
		"something else entirely": {valid, "hello", "cannot unmarshal"},
		"nothing":                 {valid, "", "the file is empty"},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Contains(t, valid, test[0])
			_, err := plan.Load(strings.NewReader(strings.Replace(valid, test[0], test[1], 1)))
			require.ErrorContains(t, err, test[2])
		})
	}
}

func TestUndo(t *testing.T) {
	t.Parallel()
	harbor := episodes(show("Night Harbor", history.IDs{SIMKL: 1, TMDB: 7}), 1, 2, bulk)
	film := history.Play{Kind: history.Film, Title: show("Lantern", history.IDs{TMDB: 5}), ID: 900}
	file := plan.Undo([]plan.Change{
		{Service: "SIMKL", Do: plan.Remove, Play: harbor[0]},
		{Service: "Trakt", Do: plan.Copy, Play: film},
		{Service: "SIMKL", Do: plan.Remove, Play: harbor[1]},
	})
	var out bytes.Buffer
	require.NoError(t, file.Write(&out))
	assert.Contains(t, out.String(), "watchtidy undo")
	got, err := plan.Load(&out)
	require.NoError(t, err)
	assert.True(t, got.Undo)
	changes := got.Changes()
	require.Len(t, changes, 3)
	assert.Equal(t, plan.Copy, changes[0].Do)
	assert.Equal(t, "SIMKL", changes[0].Service)
	assert.Equal(t, bulk, changes[1].Play.At)
	assert.Equal(t, plan.Remove, changes[2].Do)
	assert.Equal(t, "Trakt", changes[2].Service)
	assert.EqualValues(t, 900, changes[2].Play.ID)
}

func FuzzLoad(f *testing.F) {
	f.Add(valid)
	f.Add("version: 2\nundo: true\ngroups: [{not_on: SIMKL, do: copy, titles: [{film: x, ids: {tmdb: 1}, plays: [{date: unknown}]}]}]")
	f.Fuzz(func(t *testing.T, text string) {
		file, err := plan.Load(strings.NewReader(text))
		if err != nil {
			return
		}
		lines := 0
		for _, group := range file.Groups {
			for _, title := range group.Titles {
				if group.Do != plan.Nothing {
					lines += len(title.Plays)
				}
			}
		}
		assert.Len(t, file.Changes(), lines, "no line may get lost on the way")
	})
}
