// Package history defines a common format for watch history from any service.
package history

import (
	"cmp"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Clean strips control characters, so text from a service can't mess with the
// terminal.
func Clean(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, text)
}

// Kind is a film or an episode. It matters for IDs, because a film and a show can
// have the same TMDB number.
type Kind string

// The two kinds.
const (
	Film    Kind = "film"
	Episode Kind = "episode"
)

// IDs are the IDs of a film, show or episode on each site. Zero means unknown.
type IDs struct {
	Trakt int64  `json:"trakt,omitempty"`
	TMDB  int64  `json:"tmdb,omitempty"`
	TVDB  int64  `json:"tvdb,omitempty"`
	SIMKL int64  `json:"simkl,omitempty"`
	IMDB  string `json:"imdb,omitempty"`
}

// Title is a film or a show.
type Title struct {
	Name string `json:"name"`
	Year int    `json:"year,omitempty"`
	IDs  IDs    `json:"ids"`
}

// ShowKeys returns a key for each shared ID of the show.
func (t Title) ShowKeys() []string { return t.IDs.keys("show") }

// String returns the name, plus the year if there is one.
func (t Title) String() string {
	name := cmp.Or(t.Name, "Untitled")
	if t.Year == 0 {
		return name
	}
	return fmt.Sprintf("%s (%d)", name, t.Year)
}

// Number is a season and episode number.
type Number struct {
	Season  int `json:"season"`
	Episode int `json:"episode"`
	// Own means the numbers only make sense on this service, so don't compare them
	// with another one.
	Own bool `json:"own_numbering,omitempty"`
	// TVDB means the numbers follow TVDB. All others follow TMDB, like Trakt does. The
	// two mostly agree, which is good enough to compare but not to write.
	TVDB bool `json:"tvdb_numbering,omitempty"`
}

// String formats the number as S01E02.
func (n Number) String() string { return fmt.Sprintf("S%02dE%02d", n.Season, n.Episode) }

// Play is a single viewing.
type Play struct {
	Kind  Kind
	Title Title
	// Number and EpisodeIDs are only set for episodes.
	Number     Number
	EpisodeIDs IDs
	// At is zero if the date is unknown.
	At time.Time
	// ID is the ID of the play itself, on services that have one.
	ID int64
	// Native is how SIMKL itself numbers the episode. Changes have to use it.
	Native Number
}

// Keys returns every key this film or episode can be matched by on another service.
func (p Play) Keys() []string {
	if p.Kind == Film {
		return p.Title.IDs.keys("film")
	}
	keys := p.EpisodeIDs.keys("episode")
	if p.Number.Own {
		return keys
	}
	for _, show := range p.Title.ShowKeys() {
		keys = append(keys, show+":"+p.Number.String())
	}
	return keys
}

func (i IDs) keys(prefix string) []string {
	var keys []string
	for _, id := range []struct {
		site   string
		number int64
	}{{"trakt", i.Trakt}, {"tmdb", i.TMDB}, {"tvdb", i.TVDB}} {
		if id.number > 0 {
			keys = append(keys, prefix+":"+id.site+":"+strconv.FormatInt(id.number, 10))
		}
	}
	if i.IMDB != "" {
		keys = append(keys, prefix+":imdb:"+i.IMDB)
	}
	return keys
}

// Library is the full history from one service.
type Library struct {
	Service string
	Plays   []Play
	// Whole lists shows marked as completed with no episodes recorded.
	Whole []Title
}
