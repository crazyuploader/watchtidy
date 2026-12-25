package audit_test

import (
	"math"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crazyuploader/watchtidy/internal/audit"
	"github.com/crazyuploader/watchtidy/internal/history"
)

func at(value string) time.Time {
	t, err := time.Parse(time.RFC3339, value)
	if err != nil {
		panic(err)
	}
	return t
}

func episode(show int64, season, number int, when time.Time) history.Play {
	return history.Play{
		Kind:   history.Episode,
		Title:  history.Title{Name: "Show", IDs: history.IDs{TMDB: show}},
		Number: history.Number{Season: season, Episode: number}, At: when,
	}
}

func film(tmdb int64, when time.Time) history.Play {
	return history.Play{Kind: history.Film, Title: history.Title{Name: "Film", IDs: history.IDs{TMDB: tmdb}}, At: when}
}

// season returns episodes that all have the same date, like a bulk mark.
func season(show int64, count int, when time.Time) []history.Play {
	var plays []history.Play
	for n := 1; n <= count; n++ {
		plays = append(plays, episode(show, 1, n, when))
	}
	return plays
}

func numbers(items []audit.Item) []string {
	var out []string
	for _, i := range items {
		out = append(out, i.Number.String())
	}
	return out
}

func check(t *testing.T, primary, other []history.Play) audit.Service {
	t.Helper()
	report := audit.Check(history.Library{Service: "A", Plays: primary}, []history.Library{{Service: "B", Plays: other}}, 10)
	require.Len(t, report.Services, 2)
	assert.Equal(t, "A", report.Primary)
	assert.Equal(t, "A", report.Services[0].Name)
	return report.Services[1]
}

func TestCheckCompares(t *testing.T) {
	t.Parallel()
	day := at("2024-05-01T20:00:00Z")
	byTVDB := episode(7, 1, 1, day)
	byTVDB.EpisodeIDs.TVDB = 501
	elsewhere := episode(99, 4, 13, day) // different numbering and show ID
	elsewhere.EpisodeIDs.TVDB = 501
	own := episode(7, 1, 1, day)
	own.EpisodeIDs, own.Number.Own = history.IDs{}, true

	tests := []struct {
		name           string
		primary, other []history.Play
		extra, missing []string
		unmatched      []string
	}{
		{name: "the same episodes are in order", primary: season(7, 2, day), other: season(7, 2, day)},
		{name: "a different date alone is no difference", primary: season(7, 2, day), other: season(7, 2, day.AddDate(0, 1, 0))},
		{name: "an episode only on the other service is extra", primary: season(7, 1, day), other: season(7, 2, day), extra: []string{"S01E02"}},
		{name: "an episode only on the primary is missing", primary: season(7, 2, day), other: season(7, 1, day), missing: []string{"S01E02"}},
		{name: "a rewatch counts once", primary: season(7, 1, day), other: append(season(7, 2, day), season(7, 2, day.AddDate(1, 0, 0))...), extra: []string{"S01E02"}},
		{name: "a shared episode id beats other numbers", primary: []history.Play{byTVDB}, other: []history.Play{elsewhere}},
		{name: "a film and a show with the same number are different", primary: []history.Play{film(7, day)}, other: []history.Play{episode(7, 1, 1, day)}, extra: []string{"S01E01"}, missing: []string{"S00E00"}},
		{name: "what has no shared name is set apart", primary: season(7, 1, day), other: append(season(7, 1, day), own), unmatched: []string{"S01E01"}},
		{name: "an episode is not missing when its show could not be compared", primary: append(season(7, 2, day), season(8, 1, day)...), other: []history.Play{own}, unmatched: []string{"S01E01"}, missing: []string{"S01E01"}},
		{name: "nothing at all", primary: nil, other: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := check(t, tt.primary, tt.other)
			assert.Equal(t, tt.extra, numbers(got.Extra), "extra")
			assert.Equal(t, tt.missing, numbers(got.Missing), "missing")
			assert.Equal(t, tt.unmatched, numbers(got.Unmatched), "unmatched")
			assert.Empty(t, got.Suspect)
		})
	}
}

func TestCheckFindsBulkMarks(t *testing.T) {
	t.Parallel()
	bulk := at("2025-03-14T09:30:12Z")

	t.Run("episodes marked together that the primary lacks are suspect", func(t *testing.T) {
		t.Parallel()
		got := check(t, season(7, 1, at("2020-01-01T10:00:00Z")), season(7, 12, bulk))
		require.Len(t, got.Bulk, 1)
		assert.Equal(t, 12, got.Bulk[0].Count)
		assert.Equal(t, 1, got.Bulk[0].Titles)
		assert.Equal(t, bulk, got.Bulk[0].From)
		assert.Len(t, got.Suspect, 11)
		assert.Empty(t, got.Extra)
	})
	t.Run("a mark that runs into the next minute is still one mark", func(t *testing.T) {
		t.Parallel()
		got := check(t, nil, append(season(7, 6, bulk), season(8, 6, bulk.Add(40*time.Second))...))
		require.Len(t, got.Bulk, 1)
		assert.Equal(t, 12, got.Bulk[0].Count)
		assert.Equal(t, 2, got.Bulk[0].Titles)
		assert.Equal(t, bulk.Add(40*time.Second), got.Bulk[0].To)
	})
	t.Run("fewer than the limit is a normal evening", func(t *testing.T) {
		t.Parallel()
		got := check(t, nil, season(7, 9, bulk))
		assert.Empty(t, got.Bulk)
		assert.Len(t, got.Extra, 9)
	})
	t.Run("the limit itself is a mark", func(t *testing.T) {
		t.Parallel()
		assert.Len(t, check(t, nil, season(7, 10, bulk)).Bulk, 1)
	})
	t.Run("a play without a date clears an episode too", func(t *testing.T) {
		t.Parallel()
		got := check(t, nil, append(season(7, 12, bulk), episode(7, 1, 3, time.Time{})))
		assert.Equal(t, []string{"S01E03"}, numbers(got.Extra))
	})
	t.Run("short episodes in a row are not a mark", func(t *testing.T) {
		t.Parallel()
		var plays []history.Play
		for n := 1; n <= 30; n++ {
			plays = append(plays, episode(7, 1, n, bulk.Add(time.Duration(n)*50*time.Second)))
		}
		got := check(t, nil, plays)
		assert.Empty(t, got.Bulk)
		assert.Len(t, got.Extra, 30)
	})
	t.Run("a slow import is one long mark", func(t *testing.T) {
		t.Parallel()
		var plays []history.Play
		for n := 1; n <= 300; n++ {
			plays = append(plays, episode(7, 1, n, bulk.Add(time.Duration(n)*2*time.Second)))
		}
		got := check(t, nil, plays)
		require.Len(t, got.Bulk, 1)
		assert.Equal(t, 300, got.Bulk[0].Count)
	})
	t.Run("a limit nobody can reach", func(t *testing.T) {
		t.Parallel()
		library := history.Library{Plays: season(7, 12, bulk)}
		assert.Empty(t, audit.Check(library, nil, math.MaxInt).Services[0].Bulk)
	})
	t.Run("a day of real watching is not a mark", func(t *testing.T) {
		t.Parallel()
		var plays []history.Play
		for n := 1; n <= 30; n++ {
			plays = append(plays, episode(7, 1, n, bulk.Add(time.Duration(n)*20*time.Minute)))
		}
		assert.Empty(t, check(t, nil, plays).Bulk)
	})
	t.Run("one real date clears an episode", func(t *testing.T) {
		t.Parallel()
		got := check(t, nil, append(season(7, 12, bulk), episode(7, 1, 3, at("2024-01-01T10:00:00Z"))))
		assert.Len(t, got.Suspect, 11)
		assert.Equal(t, []string{"S01E03"}, numbers(got.Extra))
	})
	t.Run("plays without a date are never a mark", func(t *testing.T) {
		t.Parallel()
		got := check(t, nil, season(7, 12, time.Time{}))
		assert.Empty(t, got.Bulk)
		assert.Len(t, got.Extra, 12)
	})
	t.Run("the primary shows its own marks", func(t *testing.T) {
		t.Parallel()
		report := audit.Check(history.Library{Service: "A", Plays: season(7, 12, bulk)}, nil, 10)
		require.Len(t, report.Services, 1)
		assert.Len(t, report.Services[0].Bulk, 1)
		assert.Empty(t, report.Services[0].Suspect)
	})
}

func TestCheckCounts(t *testing.T) {
	t.Parallel()
	day := at("2024-05-01T20:00:00Z")
	whole := []history.Title{{Name: "Marked"}}
	report := audit.Check(history.Library{
		Service: "A", Whole: whole,
		Plays: []history.Play{film(1, day), film(1, day.AddDate(1, 0, 0)), episode(7, 1, 1, day)},
	}, nil, 10)
	got := report.Services[0]
	assert.Equal(t, 1, got.Films)
	assert.Equal(t, 1, got.Episodes)
	assert.Equal(t, 3, got.Plays)
	assert.Equal(t, whole, got.Whole)
}

// Trakt has shows where two seasons share the same TVDB episode IDs.
func TestCheckKeepsEpisodesWithASharedIDApart(t *testing.T) {
	t.Parallel()
	day := at("2024-05-01T20:00:00Z")
	shared := func(season int, own int64) history.Play {
		play := episode(7, season, 1, day)
		play.EpisodeIDs = history.IDs{TMDB: own, TVDB: 500}
		return play
	}
	first, second := shared(1, 101), shared(2, 102)
	primary := []history.Play{first, second}

	report := audit.Check(history.Library{Service: "A", Plays: primary}, nil, 10)
	assert.Equal(t, 2, report.Services[0].Episodes)
	assert.Equal(t, []string{"S02E01"}, numbers(check(t, primary, []history.Play{first}).Missing))
	assert.Equal(t, []string{"S02E01"}, numbers(check(t, []history.Play{first}, append(primary, second)).Extra))

	other := []history.Play{shared(5, 901), shared(6, 902)}
	assert.Empty(t, check(t, primary, other).Extra, "each could be either of the two")
	assert.Empty(t, check(t, primary, other).Missing)

	// With nothing but the shared ID to go by, it could be either of them.
	unclear := episode(0, 9, 9, day)
	unclear.EpisodeIDs.TVDB = 500
	got := check(t, primary, []history.Play{unclear})
	assert.Empty(t, got.Missing)
	assert.Empty(t, got.Extra)
}

func TestCheckKeepsWhatAChangeNeeds(t *testing.T) {
	t.Parallel()
	day := at("2024-05-01T20:00:00Z")
	play := episode(7, 2, 1, day)
	play.ID, play.Native = 55, history.Number{Season: 1, Episode: 14}
	again := play
	again.ID, again.At = 56, time.Time{}
	got := check(t, nil, []history.Play{play, again})
	require.Len(t, got.Extra, 1)
	assert.Equal(t, []audit.Viewing{{ID: 56}, {ID: 55, At: day}}, got.Extra[0].Plays)
	assert.Equal(t, history.Number{Season: 1, Episode: 14}, got.Extra[0].Native)
}

func TestCheckSortsByTitleThenNumber(t *testing.T) {
	t.Parallel()
	day := at("2024-05-01T20:00:00Z")
	b, a := episode(2, 1, 1, day), episode(1, 1, 1, day)
	b.Title.Name, a.Title.Name = "beta", "Alpha"
	b2 := b
	b2.Number.Episode = 10
	got := check(t, nil, []history.Play{b2, b, a})
	assert.Equal(t, []string{"S01E01", "S01E01", "S01E10"}, numbers(got.Extra))
	assert.Equal(t, "Alpha", got.Extra[0].Title.Name)
}

// The result must not depend on the order of the plays.
func FuzzCheckIgnoresOrder(f *testing.F) {
	f.Add(uint64(1), uint8(12), uint8(5))
	f.Add(uint64(7), uint8(40), uint8(0))
	f.Fuzz(func(t *testing.T, seed uint64, others, primaries uint8) {
		random := rand.New(rand.NewPCG(seed, 1)) //nolint:gosec // only shuffles test data
		start := at("2024-05-01T20:00:00Z")
		plays := make([]history.Play, 0, int(others))
		for range others {
			plays = append(plays, episode(int64(random.IntN(3)+1), 1, random.IntN(20), start.Add(time.Duration(random.IntN(400))*time.Second)))
		}
		primary := season(1, int(primaries%20), start)
		want := check(t, primary, plays)
		random.Shuffle(len(plays), func(i, j int) { plays[i], plays[j] = plays[j], plays[i] })
		assert.Equal(t, want, check(t, primary, plays))
	})
}
