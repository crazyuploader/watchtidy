package plan_test

import (
	"bytes"
	"flag"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"

	"github.com/crazyuploader/watchtidy/internal/audit"
	"github.com/crazyuploader/watchtidy/internal/history"
	"github.com/crazyuploader/watchtidy/internal/plan"
)

var update = flag.Bool("update", false, "write the golden file")

var (
	bulk  = time.Date(2025, 3, 14, 9, 30, 12, 0, time.UTC)
	older = bulk.AddDate(-1, 0, 0)
)

func show(name string, ids history.IDs) history.Title {
	return history.Title{Name: name, Year: 2019, IDs: ids}
}

func episodes(title history.Title, season, count int, at time.Time) []history.Play {
	var plays []history.Play
	for n := 1; n <= count; n++ {
		plays = append(plays, history.Play{
			Kind: history.Episode, Title: title, At: at, ID: int64(season*100 + n),
			Number: history.Number{Season: season, Episode: n}, EpisodeIDs: history.IDs{TVDB: int64(season*1000 + n)},
		})
	}
	return plays
}

func sample() audit.Report {
	harbor := show("Night Harbor", history.IDs{SIMKL: 1, TMDB: 7})
	anime := episodes(show("Second Season: The \"Return\"", history.IDs{SIMKL: 2, TMDB: 8}), 2, 1, bulk)[0]
	anime.ID, anime.Native = 0, history.Number{Season: 1, Episode: 1}
	own := anime
	own.Number, own.Native, own.EpisodeIDs.TVDB = history.Number{Season: 1, Episode: 2, Own: true}, history.Number{Season: 1, Episode: 2}, 2002
	film := history.Play{Kind: history.Film, Title: history.Title{Name: "Lantern", Year: 2008, IDs: history.IDs{Trakt: 5, IMDB: "tt5"}}, ID: 900}
	filed := episodes(show("Lantern", history.IDs{SIMKL: 3, IMDB: "tt5"}), 1, 1, older)

	simkl := append(episodes(harbor, 1, 9, bulk), anime, own)
	simkl = append(simkl, episodes(show("Old Import", history.IDs{SIMKL: 4, TMDB: 9}), 1, 10, older.AddDate(0, 0, -5))...)
	simkl = append(simkl, filed...)
	return audit.Check(
		history.Library{Service: "Trakt", Plays: []history.Play{film}},
		[]history.Library{{Service: "SIMKL", Plays: simkl}, {Service: "MDBList", Plays: []history.Play{film}}}, 10)
}

func TestNew(t *testing.T) {
	t.Parallel()
	got := plan.New(sample(), time.UTC)
	require.Len(t, got.Groups, 4)

	assert.Equal(t, "Marked in bulk on 9 Mar 2024 09:30 (10 episodes of 1 show)", got.Groups[0].Found)
	assert.Equal(t, "Marked in bulk on 14 Mar 2025 09:30 (11 episodes of 2 shows)", got.Groups[1].Found)
	assert.Equal(t, "Not only marked in bulk (1 episode of 1 show)", got.Groups[2].Found)
	assert.Equal(t, "SIMKL", got.Groups[2].On)
	assert.Equal(t, "Trakt", got.Groups[2].NotOn)
	assert.Equal(t, "Missing on SIMKL (1 film)", got.Groups[3].Found)
	assert.Equal(t, "Trakt", got.Groups[3].On)
	assert.Equal(t, "SIMKL", got.Groups[3].NotOn)
	for _, group := range got.Groups {
		assert.Equal(t, plan.Nothing, group.Do, "the user has to decide")
	}
}

func TestNewKeepsPlaysApartThatWereMarkedOnDifferentDays(t *testing.T) {
	t.Parallel()
	harbor := show("Night Harbor", history.IDs{TMDB: 7})
	plays := append(episodes(harbor, 1, 10, bulk), episodes(harbor, 1, 10, older)...)
	got := plan.New(audit.Check(history.Library{Service: "A"}, []history.Library{{Service: "B", Plays: plays}}, 10), time.UTC)
	require.Len(t, got.Groups, 2)
	for _, group := range got.Groups {
		require.Len(t, group.Titles, 1)
		assert.Len(t, group.Titles[0].Plays, 10)
	}
}

func TestNewWithoutDifferences(t *testing.T) {
	t.Parallel()
	assert.Empty(t, plan.New(audit.Check(history.Library{Service: "A"}, []history.Library{{Service: "B"}}, 10), time.UTC).Groups)
}

func TestWrite(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	require.NoError(t, plan.New(sample(), time.UTC).Write(&out))
	const golden = "testdata/plan.golden.yaml"
	if *update {
		require.NoError(t, os.WriteFile(golden, out.Bytes(), 0o600))
	}
	want, err := os.ReadFile(golden)
	require.NoError(t, err)
	assert.Equal(t, string(want), out.String())

	// Any YAML reader has to get the same values back.
	var got struct {
		Version int
		Groups  []struct {
			FoundOn string `yaml:"found_on"`
			Do      string
			Titles  []struct {
				Show, Film, Note string
				IDs              map[string]any
				Plays            []map[string]any
			}
		}
	}
	require.NoError(t, yaml.Unmarshal(out.Bytes(), &got))
	assert.Equal(t, 1, got.Version)
	require.Len(t, got.Groups, 4)
	second := got.Groups[1].Titles[1]
	assert.Equal(t, `Second Season: The "Return" (2019)`, second.Show)
	assert.Equal(t, map[string]any{"episode": "S02E01", "native": "S01E01", "date": "2025-03-14T09:30:12Z", "ids": map[string]any{"tvdb": 2001}}, second.Plays[1])
	assert.Equal(t, map[string]any{"native": "S01E02", "date": "2025-03-14T09:30:12Z", "ids": map[string]any{"tvdb": 2002}}, second.Plays[0], "its number means nothing elsewhere")
	film := got.Groups[3].Titles[0]
	assert.Equal(t, "Lantern (2008)", film.Film)
	assert.Equal(t, map[string]any{"date": "unknown", "play": 900}, film.Plays[0])
	assert.Contains(t, film.Note, `"Lantern (2019)"`)
	assert.Contains(t, got.Groups[2].Titles[0].Note, `"Lantern (2008)"`)
}
