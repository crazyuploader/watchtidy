package change

import (
	"slices"
	"strconv"

	"github.com/crazyuploader/watchtidy/internal/history"
	"github.com/crazyuploader/watchtidy/internal/plan"
)

// difference is what a change really did to an account.
type difference struct {
	added, removed []history.Play // as planned
	extra, lost    []history.Play // not planned, but surely because of the change
	other          []history.Play // not planned, and maybe the user watched it just now
	failed         []history.Play // planned, but it didn't happen
}

// surprises returns what nobody asked for.
func (d difference) surprises(service string) []plan.Change {
	return difference{extra: d.extra, lost: d.lost, other: d.other}.changes(service)
}

// changes returns everything that happened, planned or not, so that undo covers it.
func (d difference) changes(service string) []plan.Change {
	var out []plan.Change
	for _, play := range slices.Concat(d.added, d.extra) {
		out = append(out, plan.Change{Service: service, Do: plan.Copy, Play: play})
	}
	for _, play := range slices.Concat(d.removed, d.lost) {
		out = append(out, plan.Change{Service: service, Do: plan.Remove, Play: play})
	}
	for _, play := range d.other {
		out = append(out, plan.Change{Service: service, Do: plan.Copy, Play: play, Unplanned: true})
	}
	return out
}

// record identifies a play in the library of one service.
type record struct {
	id     int64
	kind   history.Kind
	title  history.IDs
	native history.Number
	at     int64
}

func recordOf(p history.Play) record {
	if p.ID != 0 {
		return record{id: p.ID, at: p.At.Unix()}
	}
	return record{kind: p.Kind, title: p.Title.IDs, native: p.Native, at: p.At.Unix()}
}

// only returns the plays of a that are not in b.
func only(a, b []history.Play) []history.Play {
	count := map[record]int{}
	for _, p := range b {
		count[recordOf(p)]++
	}
	var out []history.Play
	for _, p := range a {
		if count[recordOf(p)] > 0 {
			count[recordOf(p)]--
			continue
		}
		out = append(out, p)
	}
	return out
}

func compare(do plan.Action, planned, before, after []history.Play) difference {
	gone, added := only(before, after), only(after, before)
	if do == plan.Remove {
		return difference{
			removed: only(gone, only(gone, planned)), lost: only(gone, planned),
			failed: only(planned, gone),
		}
	}
	d := difference{lost: gone}
	byName := map[string][]int{}
	for i, p := range added {
		for _, name := range names(p) {
			byName[name] = append(byName[name], i)
		}
	}
	used := make([]bool, len(added))
	for _, p := range planned {
		at := -1
		for _, name := range names(p) {
			if i := slices.IndexFunc(byName[name], func(i int) bool { return !used[i] }); i >= 0 {
				at = byName[name][i]
				break
			}
		}
		if at < 0 {
			d.failed = append(d.failed, p)
			continue
		}
		used[at] = true
		d.added = append(d.added, added[at])
	}
	for i, p := range added {
		switch {
		case used[i]:
		case slices.ContainsFunc(planned, func(q history.Play) bool { return !p.At.IsZero() && minute(p.At) == minute(q.At) }):
			d.extra = append(d.extra, p)
		case slices.ContainsFunc(planned, func(q history.Play) bool { return p.Kind == q.Kind && related(p.Title.IDs, q.Title.IDs) }):
			d.other = append(d.other, p)
		}
		// Anything else is somebody watching something else right now.
	}
	return d
}

// names returns all the names of a play, with its date.
func names(p history.Play) []string {
	date := " " + strconv.FormatInt(minute(p.At), 10)
	var out []string
	if p.Title.IDs.SIMKL > 0 {
		out = append(out, "simkl:"+strconv.FormatInt(p.Title.IDs.SIMKL, 10)+":"+string(p.Kind)+":"+p.Native.String()+date)
	}
	for _, key := range p.Keys() {
		out = append(out, key+date)
	}
	return out
}

// related reports whether both sets are about the same title.
func related(a, b history.IDs) bool {
	return a.Trakt != 0 && a.Trakt == b.Trakt || a.TMDB != 0 && a.TMDB == b.TMDB || a.TVDB != 0 && a.TVDB == b.TVDB ||
		a.SIMKL != 0 && a.SIMKL == b.SIMKL || a.IMDB != "" && a.IMDB == b.IMDB
}
