// Package audit compares watch histories and finds plays that were marked in bulk.
package audit

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/crazyuploader/watchtidy/internal/history"
)

// markGap is how close together the plays of a bulk mark are. Trakt drops seconds, so
// it has to be a full minute.
const markGap = time.Minute

// Item is a film or episode with all of its watch dates.
type Item struct {
	Kind       history.Kind   `json:"kind"`
	Title      history.Title  `json:"title"`
	Number     history.Number `json:"number,omitzero"`
	EpisodeIDs history.IDs    `json:"episode_ids,omitzero"`
	Native     history.Number `json:"native_number,omitzero"`
	Plays      []Viewing      `json:"plays"`

	keys []string
}

// Viewing is one play of an item.
type Viewing struct {
	// At is zero if the date is unknown.
	At time.Time `json:"at,omitzero"`
	ID int64     `json:"id,omitempty"`
}

// Mark is a bulk mark: a group of plays too close together to be real viewing.
type Mark struct {
	From   time.Time `json:"from"`
	To     time.Time `json:"to"`
	Count  int       `json:"count"`
	Titles int       `json:"titles"`
}

func (m Mark) contains(t time.Time) bool { return !t.Before(m.From) && !t.After(m.To) }

// Service is the result for one service. Each item is in at most one of its lists.
type Service struct {
	Name     string `json:"name"`
	Films    int    `json:"films"`
	Episodes int    `json:"episodes"`
	Plays    int    `json:"plays"`
	Bulk     []Mark `json:"bulk_marks"`
	// Suspect items are not on the primary, and all their dates are in bulk marks.
	Suspect []Item `json:"suspect"`
	// Extra items are not on the primary, but have at least one normal or unknown date.
	Extra []Item `json:"extra"`
	// Missing items are only on the primary. Shows with Unmatched episodes are skipped.
	Missing []Item `json:"missing"`
	// Unmatched items have no ID in common with other services.
	Unmatched []Item          `json:"unmatched"`
	Whole     []history.Title `json:"completed_without_episodes"`
}

// Version is the version of the JSON form of a report.
const Version = 2

// Report is the result for all services, starting with the primary.
type Report struct {
	Version  int       `json:"version"`
	Primary  string    `json:"primary"`
	Services []Service `json:"services"`
}

// Check compares each library with the primary. It takes at least bulkMin plays to
// make a bulk mark.
func Check(primary history.Library, others []history.Library, bulkMin int) Report {
	items := collect(primary.Plays)
	report := Report{Version: Version, Primary: primary.Service, Services: []Service{describe(primary, items, bulkMin)}}
	for _, other := range others {
		theirs := collect(other.Plays)
		result := describe(other, theirs, bulkMin)
		result.compare(items, theirs)
		report.Services = append(report.Services, result)
	}
	return report
}

func describe(library history.Library, items []Item, bulkMin int) Service {
	s := Service{Name: library.Service, Plays: len(library.Plays), Whole: library.Whole, Bulk: findMarks(library.Plays, bulkMin)}
	for _, item := range items {
		if item.Kind == history.Film {
			s.Films++
		} else {
			s.Episodes++
		}
	}
	return s
}

// compare fills the lists. If it can't tell, it treats an item as being on both
// services. A false "extra" could get a real play deleted, and a false "missing"
// could get one added twice.
func (s *Service) compare(primary, theirs []Item) {
	matched, onPrimary := match(primary, theirs)
	unclear := map[string]bool{} // shows with unmatched episodes
	for i, item := range theirs {
		switch {
		case matched[i]:
		case len(item.keys) == 0:
			s.Unmatched = append(s.Unmatched, item)
			for _, key := range item.Title.ShowKeys() {
				unclear[key] = true
			}
		case s.onlyBulk(item):
			s.Suspect = append(s.Suspect, item)
		default:
			s.Extra = append(s.Extra, item)
		}
	}
	for i, item := range primary {
		if onPrimary[i] || len(item.keys) == 0 {
			continue
		}
		if item.Kind == history.Episode && slices.ContainsFunc(item.Title.ShowKeys(), func(key string) bool { return unclear[key] }) {
			continue // may be one of the unmatched episodes
		}
		s.Missing = append(s.Missing, item)
	}
}

// Items groups plays into items, sorted by title and episode number.
func Items(plays []history.Play) []Item { return collect(plays) }

// Absent returns the plays of films and episodes that are not in the library at all.
func Absent(library, plays []history.Play) []history.Play {
	items := collect(plays)
	matched, _ := match(collect(library), items)
	absent := map[string]bool{}
	for i, item := range items {
		if !matched[i] {
			absent[strings.Join(item.keys, " ")] = true
		}
	}
	return slices.DeleteFunc(slices.Clone(plays), func(p history.Play) bool { return !absent[strings.Join(p.Keys(), " ")] })
}

// match reports which items of each library are also in the other one. Some IDs
// are wrong on the services themselves and belong to several episodes. Those are
// only used for what is left after matching by unique ones.
func match(primary, theirs []Item) (matched, onPrimary []bool) {
	matched, onPrimary = make([]bool, len(theirs)), make([]bool, len(primary))
	primaryByKey, theirsByKey := index(primary), index(theirs)
	for i, item := range theirs {
		for _, key := range item.keys {
			if at := primaryByKey[key]; len(at) == 1 && len(theirsByKey[key]) == 1 {
				matched[i], onPrimary[at[0]] = true, true
			}
		}
	}
	taken := slices.Clone(onPrimary)
	for i, item := range theirs {
		if matched[i] {
			continue
		}
		for _, key := range item.keys {
			for _, at := range primaryByKey[key] {
				if !taken[at] {
					matched[i], onPrimary[at] = true, true
				}
			}
		}
	}
	return matched, onPrimary
}

func index(items []Item) map[string][]int {
	byKey := map[string][]int{}
	for i, item := range items {
		for _, key := range item.keys {
			byKey[key] = append(byKey[key], i)
		}
	}
	return byKey
}

// MarkOf returns the index of the bulk mark that a play belongs to, or -1.
func (s *Service) MarkOf(v Viewing) int {
	return slices.IndexFunc(s.Bulk, func(m Mark) bool { return !v.At.IsZero() && m.contains(v.At) })
}

func (s *Service) onlyBulk(item Item) bool {
	return !slices.ContainsFunc(item.Plays, func(v Viewing) bool { return s.MarkOf(v) < 0 })
}

// collect groups plays into items, sorted by title and episode number. Two plays
// are the same item if all their keys agree. A single one is not enough, because
// Trakt has episodes that share a TVDB ID.
func collect(plays []history.Play) []Item {
	plays = slices.Clone(plays)
	slices.SortStableFunc(plays, comparePlays)
	var items []Item
	seen := map[string]int{}
	for _, play := range plays {
		keys := play.Keys()
		name := strings.Join(keys, " ")
		at, ok := seen[name]
		if !ok || name == "" {
			at = len(items)
			seen[name] = at
			items = append(items, Item{Kind: play.Kind, Title: play.Title, Number: play.Number, EpisodeIDs: play.EpisodeIDs, Native: play.Native, keys: keys})
		}
		items[at].Plays = append(items[at].Plays, Viewing{At: play.At, ID: play.ID})
	}
	return items
}

func comparePlays(a, b history.Play) int {
	return cmp.Or(
		strings.Compare(strings.ToLower(a.Title.Name), strings.ToLower(b.Title.Name)),
		cmp.Compare(a.Title.Year, b.Title.Year),
		cmp.Compare(a.Number.Season, b.Number.Season),
		cmp.Compare(a.Number.Episode, b.Number.Episode),
		strings.Compare(strings.Join(a.Keys(), " "), strings.Join(b.Keys(), " ")),
		a.At.Compare(b.At),
		cmp.Compare(a.ID, b.ID),
	)
}

// findMarks looks for bulkMin plays within markGap of each other. Overlapping groups
// become one mark, because a slow import can take minutes.
func findMarks(plays []history.Play, bulkMin int) []Mark {
	dated := slices.DeleteFunc(slices.Clone(plays), func(p history.Play) bool { return p.At.IsZero() })
	slices.SortFunc(dated, func(a, b history.Play) int { return a.At.Compare(b.At) })
	crowded := func(first int) bool {
		if bulkMin > len(dated)-first {
			return false
		}
		return dated[first+bulkMin-1].At.Sub(dated[first].At) <= markGap
	}
	var marks []Mark
	for start := 0; start < len(dated); start++ {
		if !crowded(start) {
			continue
		}
		end := start + bulkMin // the first play after the mark
		for next := start + 1; next < end; next++ {
			if crowded(next) {
				end = next + bulkMin
			}
		}
		titles := map[history.Title]bool{}
		for _, play := range dated[start:end] {
			titles[play.Title] = true
		}
		marks = append(marks, Mark{From: dated[start].At, To: dated[end-1].At, Count: end - start, Titles: len(titles)})
		start = end - 1
	}
	return marks
}
