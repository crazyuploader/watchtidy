package report_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crazyuploader/watchtidy/internal/audit"
	"github.com/crazyuploader/watchtidy/internal/history"
	"github.com/crazyuploader/watchtidy/internal/report"
)

var update = flag.Bool("update", false, "write the golden files")

func sample() audit.Report {
	bulk := time.Date(2025, 3, 14, 9, 30, 12, 0, time.UTC)
	title := func(name string, id int64) history.Title {
		return history.Title{Name: name, Year: 2001, IDs: history.IDs{TMDB: id}}
	}
	episodes := func(name string, id int64, from, to int, at time.Time) []history.Play {
		var plays []history.Play
		for n := from; n <= to; n++ {
			plays = append(plays, history.Play{Kind: history.Episode, Title: title(name, id), Number: history.Number{Season: 1, Episode: n}, At: at})
		}
		return plays
	}
	film := func(name string, id int64) history.Play {
		return history.Play{Kind: history.Film, Title: title(name, id), At: bulk.AddDate(-1, 0, 0)}
	}
	primary := append(episodes("Night Harbor", 1, 1, 2, bulk.AddDate(-1, 0, 0)), film("Lantern", 50), film("Kept", 51))
	other := append(episodes("Night Harbor", 1, 2, 1200, bulk), film("Kept", 51))
	for i := range 12 {
		other = append(other, episodes("Extra "+string(rune('A'+i)), int64(100+i), 1, 1, bulk.AddDate(0, 0, -i-1))...)
	}
	other = append(other, history.Play{Kind: history.Film, Title: history.Title{Name: "No IDs"}})
	return audit.Check(
		history.Library{Service: "Trakt", Plays: primary},
		[]history.Library{
			{Service: "SIMKL", Plays: other, Whole: []history.Title{title("Only A Status", 9)}},
			{Service: "MDBList", Plays: primary},
		}, 10)
}

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		require.NoError(t, os.WriteFile(path, got, 0o600))
	}
	want, err := os.ReadFile(path) //nolint:gosec // a fixed folder
	require.NoError(t, err)
	assert.Equal(t, string(want), string(got))
}

func TestText(t *testing.T) {
	t.Parallel()
	for name, all := range map[string]bool{"short.golden": false, "all.golden": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			require.NoError(t, report.Text(&out, sample(), report.Options{All: all, Location: time.UTC}))
			golden(t, name, out.Bytes())
		})
	}
}

func TestJSONKeepsEverything(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	require.NoError(t, report.JSON(&out, sample()))
	var got struct {
		Primary  string
		Services []struct {
			Name    string
			Suspect []struct {
				Title struct{ Name string }
				Plays []struct{ At time.Time }
			}
			Missing []json.RawMessage
			Extra   []json.RawMessage
		}
	}
	require.NoError(t, json.Unmarshal(out.Bytes(), &got))
	assert.Equal(t, "Trakt", got.Primary)
	require.Len(t, got.Services, 3)
	assert.Len(t, got.Services[1].Suspect, 1198)
	assert.Equal(t, "Night Harbor", got.Services[1].Suspect[0].Title.Name)
	assert.Len(t, got.Services[1].Suspect[0].Plays, 1)
	assert.NotNil(t, got.Services[2].Extra, "an empty list is [], not null")
	assert.Empty(t, got.Services[2].Extra)
}

func TestGroups(t *testing.T) {
	t.Parallel()
	groups := report.Groups(sample().Services[1].Extra)
	require.Len(t, groups, 12)
	assert.Equal(t, "Extra A (2001)", groups[0].Title.String())
	assert.Equal(t, "1 episode", groups[0].Count())
	film := report.Groups([]audit.Item{{Kind: history.Film, Title: history.Title{Name: "Lantern"}}})
	assert.Equal(t, "film", film[0].Count())
}
