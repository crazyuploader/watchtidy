package history_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/crazyuploader/watchtidy/internal/history"
)

func TestTitleString(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "Night Harbor (2019)", history.Title{Name: "Night Harbor", Year: 2019}.String())
	assert.Equal(t, "Night Harbor", history.Title{Name: "Night Harbor"}.String())
	assert.Equal(t, "Untitled", history.Title{}.String())
}

func TestClean(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "Amélie [31mred 日本", history.Clean("Amélie \x1b[31mred\r\n\u009b 日本"))
}

func TestPlayKeys(t *testing.T) {
	t.Parallel()
	ids := history.IDs{Trakt: 1, TMDB: 2, TVDB: 3, SIMKL: 4, IMDB: "tt5"}
	tests := []struct {
		name string
		play history.Play
		want []string
	}{
		{
			name: "a film is known by the ids of every shared site, not by the one of SIMKL",
			play: history.Play{Kind: history.Film, Title: history.Title{IDs: ids}},
			want: []string{"film:trakt:1", "film:tmdb:2", "film:tvdb:3", "film:imdb:tt5"},
		},
		{
			name: "an episode is known by its own ids and by its place in the show",
			play: history.Play{
				Kind: history.Episode, Title: history.Title{IDs: history.IDs{TMDB: 2}},
				Number: history.Number{Season: 1, Episode: 12}, EpisodeIDs: history.IDs{TVDB: 9},
			},
			want: []string{"episode:tvdb:9", "show:tmdb:2:S01E12"},
		},
		{
			name: "numbers that only one service uses are not a name",
			play: history.Play{
				Kind: history.Episode, Title: history.Title{IDs: history.IDs{TMDB: 2}},
				Number: history.Number{Season: 1, Episode: 12, Own: true}, EpisodeIDs: history.IDs{TVDB: 9},
			},
			want: []string{"episode:tvdb:9"},
		},
		{
			name: "without ids there is no name",
			play: history.Play{Kind: history.Episode, Number: history.Number{Season: 1, Episode: 1}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, tt.play.Keys())
		})
	}
}
