package cli_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// title is a show or a film in the catalog that the fake services share. Episodes have
// TMDB numbers. SIMKL files season 2 of an anime as an entry of its own, from 1 again.
type title struct {
	Name                       string
	Trakt, TMDB, TVDB, SIMKL   int
	Film, Anime                bool
	FirstSeason, Count, Rating int
}

var catalog = []*title{
	{Name: "Night Harbor", Trakt: 1, TMDB: 7, TVDB: 70, SIMKL: 100, FirstSeason: 1, Count: 12},
	{Name: "Second Season", Trakt: 2, TMDB: 8, TVDB: 80, SIMKL: 200, FirstSeason: 2, Count: 5, Anime: true},
	{Name: "Lantern", Trakt: 3, TMDB: 9, SIMKL: 300, Film: true},
	{Name: "Daily Show", Trakt: 4, TMDB: 10, TVDB: 100, SIMKL: 400, FirstSeason: 1, Count: 3},
}

type play struct {
	id      int
	title   *title
	episode int
	at      time.Time
}

func (t *title) episodeID(episode int) int { return t.TMDB*1000 + episode }

// store is one account with the habits of one service.
type store struct {
	mu      sync.Mutex
	name    string
	plays   []play
	next    int
	slow    int // how many reads miss a change
	lag     int
	old     []play
	writes  int
	onWrite func()
	fail    int // the number of the write that gets a server error
}

func (s *store) put(t *title, episode int, at time.Time) {
	switch s.name {
	case "trakt":
		at = at.Truncate(time.Minute)
	case "simkl": // one date for each episode, and a second one changes nothing
		if slices.ContainsFunc(s.plays, func(p play) bool { return p.title == t && p.episode == episode }) {
			return
		}
	case "mdblist": // merges what is less than 12 hours apart
		if slices.ContainsFunc(s.plays, func(p play) bool {
			return p.title == t && p.episode == episode && p.at.Sub(at).Abs() < 12*time.Hour
		}) {
			return
		}
	}
	s.next++
	s.plays = append(s.plays, play{s.next, t, episode, at})
}

func (s *store) state() []string {
	var out []string
	for _, p := range s.plays {
		out = append(out, fmt.Sprintf("%s %d %s", p.title.Name, p.episode, p.at.Format("2006-01-02 15:04")))
	}
	slices.Sort(out)
	return out
}

type request struct {
	Movies, Shows []struct {
		IDs         map[string]any
		WatchedAt   string `json:"watched_at"`
		TMDBSeasons bool   `json:"use_tmdb_seasons"`
		Seasons     []struct {
			Number   int
			Episodes []struct {
				Number    int
				WatchedAt string `json:"watched_at"`
			}
		}
	}
	Episodes []struct {
		IDs       map[string]any
		WatchedAt string `json:"watched_at"`
	}
	IDs     []int `json:"ids"`
	PlayIDs []int `json:"play_ids"`
}

func byID(ids map[string]any) *title {
	for _, t := range catalog {
		for site, id := range map[string]int{"trakt": t.Trakt, "tmdb": t.TMDB, "tvdb": t.TVDB, "simkl": t.SIMKL} {
			if id > 0 && ids[site] == float64(id) {
				return t
			}
		}
	}
	return nil
}

func (s *store) date(text string) time.Time {
	if text == "unknown" && s.name == "trakt" {
		return time.Unix(0, 0).UTC()
	}
	at, err := time.Parse(time.RFC3339, text)
	if err != nil {
		return time.Now().UTC() // all of them do this
	}
	return at
}

// write handles both directions: do is called for every film and episode that is named.
func (s *store) write(t *testing.T, r *http.Request, do func(t *title, episode int, at time.Time), whole func(t *title)) request {
	t.Helper()
	var body request
	assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
	for _, m := range body.Movies {
		if film := byID(m.IDs); film != nil {
			do(film, 0, s.date(m.WatchedAt))
		}
	}
	for _, e := range body.Episodes {
		for _, show := range catalog {
			for n := 1; n <= show.Count; n++ {
				if e.IDs["tmdb"] == float64(show.episodeID(n)) || e.IDs["trakt"] == float64(show.episodeID(n)) || e.IDs["tvdb"] == float64(show.episodeID(n)) {
					do(show, n, s.date(e.WatchedAt))
				}
			}
		}
	}
	for _, m := range body.Shows {
		show := byID(m.IDs)
		if show == nil {
			continue
		}
		if len(m.Seasons) == 0 {
			whole(show)
		}
		for _, season := range m.Seasons {
			first := show.FirstSeason
			if s.name == "simkl" && show.Anime && !m.TMDBSeasons {
				first = 1
			}
			for _, e := range season.Episodes {
				if season.Number == first && e.Number <= show.Count {
					do(show, e.Number, s.date(e.WatchedAt))
				}
			}
		}
	}
	return body
}

func (s *store) handler(t *testing.T) http.Handler {
	t.Helper()
	mux := http.NewServeMux()
	add := func(w http.ResponseWriter, r *http.Request) {
		s.write(t, r, s.put, func(show *title) {
			for n := 1; n <= show.Count; n++ {
				s.put(show, n, time.Now())
			}
		})
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("{}"))
	}
	drop := func(remove func(play) bool) { s.plays = slices.DeleteFunc(s.plays, remove) }
	reply := func(w http.ResponseWriter, value any) { _ = json.NewEncoder(w).Encode(value) }
	ids := func(show *title) map[string]any {
		return map[string]any{"trakt": show.Trakt, "tmdb": show.TMDB, "tvdb": show.TVDB}
	}
	switch s.name {
	case "trakt":
		mux.HandleFunc("GET /sync/history", func(w http.ResponseWriter, r *http.Request) {
			plays := s.plays
			if s.lag > 0 {
				s.lag--
				plays = s.old
			}
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			w.Header().Set("X-Pagination-Page-Count", strconv.Itoa(max(1, (len(plays)+249)/250)))
			out := []any{}
			for _, p := range plays[min((page-1)*250, len(plays)):min(page*250, len(plays))] {
				entry := map[string]any{"id": p.id, "watched_at": p.at}
				about := map[string]any{"title": p.title.Name, "ids": ids(p.title)}
				if p.title.Film {
					entry["type"], entry["movie"] = "movie", about
				} else {
					id := p.title.episodeID(p.episode)
					entry["type"], entry["show"] = "episode", about
					entry["episode"] = map[string]any{"season": p.title.FirstSeason, "number": p.episode, "ids": map[string]any{"trakt": id, "tmdb": id, "tvdb": id}}
				}
				out = append(out, entry)
			}
			reply(w, out)
		})
		mux.HandleFunc("POST /sync/history", add)
		mux.HandleFunc("POST /sync/history/remove", func(w http.ResponseWriter, r *http.Request) {
			body := s.write(t, r, nil, nil)
			drop(func(p play) bool { return slices.Contains(body.IDs, p.id) })
			reply(w, map[string]any{})
		})
	case "mdblist":
		mux.HandleFunc("GET /sync/watched", func(w http.ResponseWriter, r *http.Request) {
			films, episodes := []any{}, []any{}
			for _, p := range s.plays {
				about := map[string]any{"title": p.title.Name, "ids": ids(p.title)}
				switch kind := r.URL.Query().Get("mediatype"); {
				case p.title.Film && kind == "movie":
					films = append(films, map[string]any{"play_id": p.id, "watched_at": p.at, "movie": about})
				case !p.title.Film && kind == "episode":
					episodes = append(episodes, map[string]any{"play_id": p.id, "watched_at": p.at, "episode": map[string]any{
						"season": p.title.FirstSeason, "number": p.episode, "show": about, "ids": map[string]any{"tmdb": p.title.episodeID(p.episode)},
					}})
				}
			}
			reply(w, map[string]any{"movies": films, "episodes": episodes})
		})
		mux.HandleFunc("POST /sync/watched", add)
		mux.HandleFunc("POST /sync/watched/plays/remove", func(w http.ResponseWriter, r *http.Request) {
			body := s.write(t, r, nil, nil)
			drop(func(p play) bool { return slices.Contains(body.PlayIDs, p.id) })
			reply(w, map[string]any{})
		})
	case "simkl":
		mux.HandleFunc("GET /sync/all-items/{kind}", func(w http.ResponseWriter, r *http.Request) {
			kind, out := r.PathValue("kind"), []any{}
			for _, show := range catalog {
				if map[bool]string{true: "movies", false: map[bool]string{true: "anime", false: "shows"}[show.Anime]}[show.Film] != kind {
					continue
				}
				about := map[string]any{"title": show.Name, "ids": map[string]any{"simkl": show.SIMKL, "tmdb": strconv.Itoa(show.TMDB)}}
				var episodes []any
				for _, p := range s.plays {
					switch {
					case p.title == show && show.Film:
						out = append(out, map[string]any{"status": "completed", "last_watched_at": p.at, "movie": about})
					case p.title == show:
						episodes = append(episodes, map[string]any{
							"number": p.episode, "watched_at": p.at, "ids": map[string]any{"tvdb_id": show.episodeID(p.episode)},
							"tmdb": map[string]any{"season": show.FirstSeason, "episode": p.episode},
						})
					}
				}
				if len(episodes) > 0 {
					out = append(out, map[string]any{"status": "watching", "show": about, "seasons": []any{map[string]any{"number": 1, "episodes": episodes}}})
				}
			}
			reply(w, map[string]any{kind: out})
		})
		mux.HandleFunc("POST /sync/history", add)
		mux.HandleFunc("POST /sync/history/remove", func(w http.ResponseWriter, r *http.Request) {
			s.write(t, r, func(show *title, episode int, _ time.Time) {
				drop(func(p play) bool { return p.title == show && p.episode == episode })
			}, func(show *title) { drop(func(p play) bool { return p.title == show }) })
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte("{}"))
		})
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/sync/") {
			s.writes++
			if s.writes == s.fail {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			s.old, s.lag = slices.Clone(s.plays), s.slow
		}
		mux.ServeHTTP(w, r)
		if s.onWrite != nil && r.Method == http.MethodPost {
			s.onWrite()
		}
	})
}

// withStores gives the world three accounts that can change. Signing in stays the same.
func (w *world) withStores(t *testing.T) map[string]*store {
	t.Helper()
	stores := map[string]*store{}
	for name, old := range w.env.Endpoints {
		s := &store{name: name, next: 100 * len(name)}
		stores[name] = s
		changes := s.handler(t)
		target, err := url.Parse(old)
		require.NoError(t, err)
		signIn := httputil.NewSingleHostReverseProxy(target)
		server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/sync/") {
				changes.ServeHTTP(rw, r)
				return
			}
			signIn.ServeHTTP(rw, r)
		}))
		t.Cleanup(server.Close)
		w.env.Endpoints[name] = server.URL
	}
	return stores
}
