package service

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/crazyuploader/watchtidy/internal/history"
	"github.com/crazyuploader/watchtidy/internal/httpx"
)

// Batch is how many plays go into one request.
const Batch = 200

const (
	noDate = "no date, and the service would use today"
	noID   = "no ID that the service knows"
)

type changes struct {
	Movies   []changedItem `json:"movies,omitempty"`
	Shows    []changedShow `json:"shows,omitempty"`
	Episodes []changedItem `json:"episodes,omitempty"`
}

type changedItem struct {
	IDs       map[string]any `json:"ids"`
	WatchedAt string         `json:"watched_at,omitempty"`
	Status    string         `json:"status,omitempty"`
}

type changedShow struct {
	IDs         map[string]any  `json:"ids"`
	TMDBSeasons bool            `json:"use_tmdb_seasons,omitempty"`
	Seasons     []changedSeason `json:"seasons"`
}

type changedSeason struct {
	Number   int              `json:"number"`
	Episodes []changedEpisode `json:"episodes"`
}

type changedEpisode struct {
	Number    int    `json:"number"`
	WatchedAt string `json:"watched_at,omitempty"`
}

// answer notes whether any answer of a service had something in "not_found". The
// services fill it in different ways, but it is always a list, or several.
type answer struct{ unknown bool }

func (a *answer) UnmarshalJSON(data []byte) error {
	var got struct {
		NotFound json.RawMessage `json:"not_found"`
	}
	if json.Unmarshal(data, &got) != nil {
		return nil // the answer is only a hint, the history shows what really happened
	}
	var list []any
	var lists map[string][]any
	if json.Unmarshal(got.NotFound, &list) != nil && json.Unmarshal(got.NotFound, &lists) == nil {
		for _, l := range lists {
			list = append(list, l...)
		}
	}
	a.unknown = a.unknown || len(list) > 0
	return nil
}

// addEpisode files an episode under its show and season.
func (c *changes) addEpisode(site string, id any, n history.Number, watchedAt string, tmdbSeasons bool) {
	at := slices.IndexFunc(c.Shows, func(s changedShow) bool { return s.IDs[site] == id && s.TMDBSeasons == tmdbSeasons })
	if at < 0 {
		at = len(c.Shows)
		c.Shows = append(c.Shows, changedShow{IDs: map[string]any{site: id}, TMDBSeasons: tmdbSeasons})
	}
	show := &c.Shows[at]
	place, found := slices.BinarySearchFunc(show.Seasons, n.Season, func(s changedSeason, number int) int { return cmp.Compare(s.Number, number) })
	if !found {
		show.Seasons = slices.Insert(show.Seasons, place, changedSeason{Number: n.Season})
	}
	season := &show.Seasons[place]
	season.Episodes = append(season.Episodes, changedEpisode{Number: n.Episode, WatchedAt: watchedAt})
}

// pick returns the first ID that is known, in the order of the sites.
func pick(ids history.IDs, sites ...string) (string, any) {
	for _, site := range sites {
		switch {
		case site == "trakt" && ids.Trakt > 0:
			return site, ids.Trakt
		case site == "tmdb" && ids.TMDB > 0:
			return site, ids.TMDB
		case site == "tvdb" && ids.TVDB > 0:
			return site, ids.TVDB
		case site == "simkl" && ids.SIMKL > 0:
			return site, ids.SIMKL
		case site == "imdb" && ids.IMDB != "":
			return site, ids.IMDB
		}
	}
	return "", nil
}

// naming says how a service wants to be told about a film or an episode.
type naming struct {
	titles, episodes []string // sites whose IDs it knows, best first
	undated          string   // what to send for an unknown date, or empty if it can't
	tmdbSeasons      bool     // whether TMDB numbers need a flag
	filmStatus       string
}

// add puts a play into a request, or returns why it can't.
func (n naming) add(c *changes, play history.Play) string {
	at := n.undated
	if !play.At.IsZero() {
		at = play.At.UTC().Format(time.RFC3339)
	}
	if at == "" {
		return noDate
	}
	site, id := pick(play.Title.IDs, n.titles...)
	if play.Kind == history.Film {
		if id == nil {
			return noID
		}
		c.Movies = append(c.Movies, changedItem{IDs: map[string]any{site: id}, WatchedAt: at, Status: n.filmStatus})
		return ""
	}
	// An ID of the episode is the safest. Then its TMDB number, because some episodes
	// share a TVDB ID with others.
	if episodeSite, episodeID := pick(play.EpisodeIDs, n.episodes...); episodeID != nil {
		c.Episodes = append(c.Episodes, changedItem{IDs: map[string]any{episodeSite: episodeID}, WatchedAt: at})
		return ""
	}
	if id != nil && !play.Number.Own && !play.Number.TVDB {
		c.addEpisode(site, id, play.Number, at, n.tmdbSeasons)
		return ""
	}
	if play.EpisodeIDs.TVDB > 0 {
		c.Episodes = append(c.Episodes, changedItem{IDs: map[string]any{"tvdb": play.EpisodeIDs.TVDB}, WatchedAt: at})
		return ""
	}
	return noID
}

// inBatches builds and sends one request for every batch of plays. Nothing is sent if
// any of the plays can't be.
func inBatches(plays []history.Play, build func(*changes, history.Play) string, send func(changes) error) error {
	var requests []changes
	for part := range slices.Chunk(plays, Batch) {
		var c changes
		for _, play := range part {
			if problem := build(&c, play); problem != "" {
				return fmt.Errorf("%s %s has %s", play.Title, play.Number, problem)
			}
		}
		requests = append(requests, c)
	}
	for _, request := range requests {
		if err := send(request); err != nil {
			return err
		}
	}
	return nil
}

// playIDs returns the IDs of the plays, and an error if one has none.
func playIDs(plays []history.Play) ([]int64, error) {
	ids := make([]int64, 0, len(plays))
	for _, play := range plays {
		if play.ID <= 0 {
			return nil, errors.New("a play without an ID can't be removed")
		}
		ids = append(ids, play.ID)
	}
	return ids, nil
}

var traktNaming = naming{titles: []string{"trakt", "tmdb", "imdb", "tvdb"}, episodes: []string{"trakt", "tmdb"}, undated: "unknown"}

// Refuses implements Account.
func (t *Trakt) Refuses(play history.Play) string { return traktNaming.add(&changes{}, play) }

// Add implements Account.
func (t *Trakt) Add(ctx context.Context, plays []history.Play) (bool, error) {
	var got answer
	err := inBatches(plays, traktNaming.add, func(c changes) error {
		_, err := t.call(ctx, "adding to Trakt", http.MethodPost, t.options.API+"/sync/history", c, &got)
		return err
	})
	return got.unknown, err
}

// Remove implements Account.
func (t *Trakt) Remove(ctx context.Context, plays []history.Play) error {
	ids, err := playIDs(plays)
	if err != nil {
		return err
	}
	for part := range slices.Chunk(ids, Batch) {
		_, err := t.call(ctx, "removing from Trakt", http.MethodPost, t.options.API+"/sync/history/remove", map[string][]int64{"ids": part}, nil)
		if err != nil {
			return err
		}
	}
	return nil
}

var mdblistNaming = naming{titles: []string{"tmdb", "imdb", "trakt", "tvdb"}, episodes: []string{"tmdb"}}

// Refuses implements Account.
func (m *MDBList) Refuses(play history.Play) string { return mdblistNaming.add(&changes{}, play) }

// Add implements Account.
func (m *MDBList) Add(ctx context.Context, plays []history.Play) (bool, error) {
	var got answer
	err := inBatches(plays, mdblistNaming.add, func(c changes) error {
		return m.post(ctx, "adding to MDBList", "/sync/watched", c, &got)
	})
	return got.unknown, err
}

// Remove implements Account.
func (m *MDBList) Remove(ctx context.Context, plays []history.Play) error {
	ids, err := playIDs(plays)
	if err != nil {
		return err
	}
	for part := range slices.Chunk(ids, Batch) {
		if err := m.post(ctx, "removing from MDBList", "/sync/watched/plays/remove", map[string][]int64{"play_ids": part}, nil); err != nil {
			return err
		}
	}
	return nil
}

func (m *MDBList) post(ctx context.Context, what, path string, body, out any) error {
	address := m.options.API + path + "?" + url.Values{"apikey": {m.key}}.Encode()
	_, err := m.client.Do(ctx, httpx.Request{What: what, Method: http.MethodPost, URL: address, JSON: body}, out)
	return err
}

var simklNaming = naming{
	titles: []string{"simkl", "tmdb", "imdb", "tvdb"}, episodes: []string{"tmdb"}, tmdbSeasons: true, filmStatus: "completed",
}

func addToSIMKL(c *changes, play history.Play) string {
	if play.Kind == history.Episode && play.Title.IDs.SIMKL > 0 && play.Native != (history.Number{}) {
		// It came from SIMKL, so SIMKL's own numbers are the exact ones.
		if play.At.IsZero() {
			return noDate
		}
		c.addEpisode("simkl", play.Title.IDs.SIMKL, play.Native, play.At.UTC().Format(time.RFC3339), false)
		return ""
	}
	return simklNaming.add(c, play)
}

// Refuses implements Account.
func (s *SIMKL) Refuses(play history.Play) string { return addToSIMKL(&changes{}, play) }

// Add implements Account.
func (s *SIMKL) Add(ctx context.Context, plays []history.Play) (bool, error) {
	var got answer
	err := inBatches(plays, addToSIMKL, func(c changes) error { return s.change(ctx, "adding to SIMKL", "/sync/history", c, &got) })
	return got.unknown, err
}

// Remove implements Account. Removing a film deletes its whole library entry, because
// SIMKL has no other way.
func (s *SIMKL) Remove(ctx context.Context, plays []history.Play) error {
	return inBatches(plays, func(c *changes, play history.Play) string {
		id := play.Title.IDs.SIMKL
		switch {
		case id == 0:
			return noID
		case play.Kind == history.Film:
			c.Movies = append(c.Movies, changedItem{IDs: map[string]any{"simkl": id}})
		case play.Native.Episode <= 0:
			return "no episode number, and SIMKL would delete the whole show"
		default:
			c.addEpisode("simkl", id, play.Native, "", false)
		}
		return ""
	}, func(c changes) error { return s.change(ctx, "removing from SIMKL", "/sync/history/remove", c, nil) })
}

func (s *SIMKL) change(ctx context.Context, what, path string, c changes, out any) error {
	for _, show := range c.Shows {
		if len(show.Seasons) == 0 || slices.ContainsFunc(show.Seasons, func(season changedSeason) bool { return len(season.Episodes) == 0 }) {
			return fmt.Errorf("%s: refused to send a show without episodes", what)
		}
	}
	query := url.Values{"client_id": {s.clientID}, "app-name": {appName}, "app-version": {s.options.Version}}
	_, err := s.client.Do(ctx, httpx.Request{
		What: what, Method: http.MethodPost, URL: s.options.API + path + "?" + query.Encode(), JSON: c,
		Header: http.Header{"Authorization": {"Bearer " + s.token}},
	}, out)
	return err
}

var (
	_ Account = (*Trakt)(nil)
	_ Account = (*SIMKL)(nil)
	_ Account = (*MDBList)(nil)
)
