// Package change carries out a plan. It reads the history again before and after every
// step, and stops as soon as something else happened than it asked for.
package change

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crazyuploader/watchtidy/internal/audit"
	"github.com/crazyuploader/watchtidy/internal/history"
	"github.com/crazyuploader/watchtidy/internal/httpx"
	"github.com/crazyuploader/watchtidy/internal/plan"
	"github.com/crazyuploader/watchtidy/internal/service"
)

var (
	// ErrUnexpected means that a service changed more than it was asked to.
	ErrUnexpected = errors.New("the service changed something else than it was asked to")
	// ErrNothingHappened means that the first small change had no effect.
	ErrNothingHappened = errors.New("the first changes had no effect")
)

// Trakt can take minutes to show a change. The others are quick.
const (
	pause      = 15 // seconds
	traktReads = 16
	otherReads = 4
)

// tries is how many small changes may fail before the rest isn't tried anymore. One
// can fail because the service doesn't know the title.
const tries = 3

// mergeTime is how close MDBList lets two plays of the same thing be.
const mergeTime = 12 * time.Hour

// Step is one kind of change on one service.
type Step struct {
	Service string
	Source  string
	Do      plan.Action
	Plays   []history.Play
}

// Skip says why some plays of the plan are left out.
type Skip struct {
	Service string
	Do      plan.Action
	Reason  string
	Plays   int
}

// Result says what happened.
type Result struct {
	Done int
	// Unsure is how many plays may have changed, because the check didn't finish.
	Unsure  int
	Failed  []plan.Change
	Skipped []Skip
	// Surprises are changes that nobody asked for.
	Surprises []plan.Change
}

// Runner changes accounts.
type Runner struct {
	Accounts map[string]service.Account
	// Current is what each account has right now. Run keeps it up to date.
	Current map[string]history.Library
	// Undo restores plays even if the episode has another play.
	Undo bool
	// Save stores the plan that reverses the changes. It is called before every change,
	// and once more with what really happened. The last plan can be empty.
	Save func(plan.File) error
	Say  func(format string, args ...any)
	// Second scales the pauses. Zero means a real second.
	Second time.Duration

	done []plan.Change
}

// Prepare compares the plan with what the accounts have now, and returns the changes
// that are still needed. Plays are added before others are removed.
func (r *Runner) Prepare(changes []plan.Change) ([]Step, []Skip) {
	var steps []Step
	var skipped []Skip
	skip := func(s Step, reason string, plays int) {
		if plays == 0 {
			return
		}
		at := slices.IndexFunc(skipped, func(k Skip) bool { return k.Service == s.Service && k.Do == s.Do && k.Reason == reason })
		if at < 0 {
			at = len(skipped)
			skipped = append(skipped, Skip{Service: s.Service, Do: s.Do, Reason: reason})
		}
		skipped[at].Plays += plays
	}
	planned := map[string][]history.Play{} // what the earlier steps add
	for _, do := range []plan.Action{plan.Copy, plan.Remove} {
		for _, step := range split(changes, do) {
			wanted := len(step.Plays)
			if do == plan.Remove {
				step.Plays = r.find(r.Current[step.Service].Plays, step.Plays)
				reason := "gone or changed since the plan was made"
				if r.Undo {
					reason = "not there. If you just changed them, wait a few minutes and try again"
				}
				skip(step, reason, wanted-len(step.Plays))
			} else {
				library := slices.Concat(r.Current[step.Service].Plays, planned[step.Service])
				step.Plays = r.absent(library, step.Plays)
				skip(step, "there already", wanted-len(step.Plays))
				step.Plays = slices.DeleteFunc(step.Plays, func(p history.Play) bool {
					reason := r.Accounts[step.Service].Refuses(p)
					if reason != "" {
						skip(step, reason, 1)
					}
					return reason != ""
				})
				if step.Service == "SIMKL" {
					latest := latestOnly(step.Plays)
					skip(step, "an older date of the same episode, and SIMKL keeps only one", len(step.Plays)-len(latest))
					step.Plays = latest
				}
				if step.Service == "MDBList" {
					apart := farApart(library, step.Plays)
					skip(step, "less than 12 hours from another play, and MDBList merges those", len(step.Plays)-len(apart))
					step.Plays = apart
				}
				planned[step.Service] = append(planned[step.Service], step.Plays...)
			}
			if len(step.Plays) > 0 {
				steps = append(steps, step)
			}
		}
	}
	return steps, skipped
}

// split sorts the changes of one kind by service and source.
func split(changes []plan.Change, do plan.Action) []Step {
	var steps []Step
	for _, c := range changes {
		if c.Do != do {
			continue
		}
		at := slices.IndexFunc(steps, func(s Step) bool { return s.Service == c.Service && s.Source == c.Source })
		if at < 0 {
			at = len(steps)
			steps = append(steps, Step{Service: c.Service, Source: c.Source, Do: do})
		}
		if do == plan.Copy {
			c.Play.ID = 0 // it belongs to the service that it comes from
		}
		if !slices.Contains(steps[at].Plays, c.Play) { // two groups can name the same play
			steps[at].Plays = append(steps[at].Plays, c.Play)
		}
	}
	return steps
}

// find returns the plays in the library that the plan means, each at most once.
func (r *Runner) find(library, wanted []history.Play) []history.Play {
	byMinute, byName := map[int64][]int{}, map[string][]int{}
	for i, p := range library {
		byMinute[minute(p.At)] = append(byMinute[minute(p.At)], i)
		for _, name := range names(p) {
			byName[name] = append(byName[name], i)
		}
	}
	used := map[int]bool{}
	var found []history.Play
	take := func(places []int, fits func(history.Play) bool) bool {
		for _, i := range places {
			if !used[i] && fits(library[i]) {
				used[i] = true
				found = append(found, library[i])
				return true
			}
		}
		return false
	}
	for _, w := range wanted {
		if take(byMinute[minute(w.At)], func(p history.Play) bool { return samePlay(w, p) }) || !r.Undo || w.ID != 0 {
			continue
		}
		// This was added, but nobody saw how the service stored it. It can have other IDs.
		for _, name := range names(w) {
			if take(byName[name], func(p history.Play) bool { return p.Kind == w.Kind }) {
				break
			}
		}
	}
	return found
}

func (r *Runner) absent(library, wanted []history.Play) []history.Play {
	if !r.Undo {
		return audit.Absent(library, wanted)
	}
	return slices.DeleteFunc(slices.Clone(wanted), func(w history.Play) bool {
		return slices.ContainsFunc(library, func(p history.Play) bool { return samePlay(w, p) })
	})
}

// farApart leaves out plays that MDBList would merge into another one.
func farApart(library, plays []history.Play) []history.Play {
	times := map[string][]time.Time{}
	note := func(p history.Play) {
		for _, key := range p.Keys() {
			times[key] = append(times[key], p.At)
		}
	}
	for _, p := range library {
		note(p)
	}
	var out []history.Play
	for _, p := range plays {
		if slices.ContainsFunc(p.Keys(), func(key string) bool {
			return slices.ContainsFunc(times[key], func(t time.Time) bool { return t.Sub(p.At).Abs() < mergeTime })
		}) {
			continue
		}
		note(p)
		out = append(out, p)
	}
	return out
}

func latestOnly(plays []history.Play) []history.Play {
	latest := map[string]time.Time{}
	name := func(p history.Play) string {
		return strings.Join(p.Keys(), " ") + strconv.FormatInt(p.Title.IDs.SIMKL, 10) + p.Native.String()
	}
	for _, p := range plays {
		if p.At.After(latest[name(p)]) {
			latest[name(p)] = p.At
		}
	}
	return slices.DeleteFunc(slices.Clone(plays), func(p history.Play) bool { return p.At.Before(latest[name(p)]) })
}

func minute(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix() / 60
}

// samePlay reports whether both are the same play on one service. It is strict, because
// a mistake removes the wrong play: everything that both sides know has to agree.
func samePlay(a, b history.Play) bool {
	if a.Kind != b.Kind || minute(a.At) != minute(b.At) || (a.ID != 0 && b.ID != 0 && a.ID != b.ID) || !agree(a.Title.IDs, b.Title.IDs) {
		return false
	}
	if a.Kind == history.Film {
		return true
	}
	none := history.Number{}
	if a.Native != none && b.Native != none {
		return a.Native == b.Native
	}
	return a.Number.Own == b.Number.Own && a.Number.Season == b.Number.Season && a.Number.Episode == b.Number.Episode
}

// agree reports whether two sets share an ID and contradict each other in none.
func agree(a, b history.IDs) bool {
	shared := a.IMDB != "" && a.IMDB == b.IMDB
	if a.IMDB != "" && b.IMDB != "" && a.IMDB != b.IMDB {
		return false
	}
	for _, id := range [][2]int64{{a.Trakt, b.Trakt}, {a.TMDB, b.TMDB}, {a.TVDB, b.TVDB}, {a.SIMKL, b.SIMKL}} {
		if id[0] == 0 || id[1] == 0 {
			continue
		}
		if id[0] != id[1] {
			return false
		}
		shared = true
	}
	return shared
}

// Run makes the changes. Each step starts with one small title and goes on when that
// worked.
func (r *Runner) Run(ctx context.Context, steps []Step) (Result, error) {
	var result Result
	for _, step := range steps {
		if err := r.step(ctx, step, &result); err != nil {
			return result, err
		}
	}
	return result, nil
}

func (r *Runner) step(ctx context.Context, step Step, result *Result) error {
	// Time has passed since the preview, and an earlier step can have added the same
	// episodes under other IDs. SIMKL would even remove an episode with a new date.
	library, err := r.Accounts[step.Service].Read(ctx)
	if err != nil {
		return err
	}
	r.Current[step.Service] = library
	previewed := len(step.Plays)
	if step.Do == plan.Copy {
		step.Plays = r.absent(library.Plays, step.Plays)
	} else {
		step.Plays = r.find(library.Plays, step.Plays)
	}
	if dropped := previewed - len(step.Plays); dropped > 0 {
		result.Skipped = append(result.Skipped, Skip{Service: step.Service, Do: step.Do, Reason: "changed since the preview", Plays: dropped})
	}

	parts := smallParts(step.Plays)
	worked := false
	for try := 0; !worked && len(parts) > 0; try++ {
		if try == tries {
			return fmt.Errorf("%s: %w", step.Service, ErrNothingHappened)
		}
		failed, err := r.part(ctx, step, parts[0], result)
		if err != nil {
			return err
		}
		worked = failed < len(parts[0])
		parts = parts[1:]
	}
	rest := slices.Concat(parts...)
	if len(rest) == 0 {
		return nil
	}
	_, err = r.part(ctx, step, rest, result)
	return err
}

// smallParts splits the plays by title, or by episode if there is only one title. The
// smallest part comes first. All plays of an episode stay together, because a second
// run leaves out episodes that have a play.
func smallParts(plays []history.Play) [][]history.Play {
	group := func(name func(history.Play) string) [][]history.Play {
		at := map[string]int{}
		var parts [][]history.Play
		for _, p := range plays {
			i, ok := at[name(p)]
			if !ok {
				i = len(parts)
				at[name(p)] = i
				parts = append(parts, nil)
			}
			parts[i] = append(parts[i], p)
		}
		slices.SortStableFunc(parts, func(a, b []history.Play) int { return cmp.Compare(len(a), len(b)) })
		return parts
	}
	title := func(p history.Play) string { return fmt.Sprint(p.Kind, p.Title) }
	if parts := group(title); len(parts) > 1 {
		return parts
	}
	return group(func(p history.Play) string { return fmt.Sprint(p.Keys(), p.Number, p.Native) })
}

// part makes one change and checks it. It returns how many plays it didn't work for.
func (r *Runner) part(ctx context.Context, step Step, plays []history.Play, result *Result) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	// If the program dies during the change, the file covers what may have happened.
	done := len(r.done)
	r.note(step, plays)
	if err := r.Save(plan.Undo(r.done)); err != nil {
		r.done = r.done[:done]
		return 0, fmt.Errorf("save the undo file, so this wasn't changed: %w", err)
	}

	account, before := r.Accounts[step.Service], r.Current[step.Service].Plays
	reads := otherReads
	if step.Service == "Trakt" {
		reads = traktReads
	}
	var writeErr error
	if step.Do == plan.Copy {
		r.Say("%s: adding %d of %d.\n", step.Service, len(plays), len(step.Plays))
		var unknown bool
		if unknown, writeErr = account.Add(ctx, plays); unknown {
			reads = otherReads // some will never show up
		}
	} else {
		r.Say("%s: removing %d of %d.\n", step.Service, len(plays), len(step.Plays))
		writeErr = account.Remove(ctx, plays)
	}
	status, answered := errors.AsType[*httpx.StatusError](writeErr)
	refused := answered && status.Code < http.StatusInternalServerError && len(plays) <= service.Batch
	if refused {
		reads = 1
	}

	seen, err := r.check(ctx, step, plays, before, reads)
	if err != nil {
		result.Unsure += len(plays)
		return len(plays), errors.Join(writeErr, err)
	}
	r.done = r.done[:done]
	r.done = append(r.done, seen.changes(step.Service)...)
	if !refused {
		r.note(step, seen.failed) // it can still show up later
	}
	saveErr := r.Save(plan.Undo(r.done))
	result.Done += len(plays) - len(seen.failed)
	for _, play := range seen.failed {
		result.Failed = append(result.Failed, plan.Change{Service: step.Service, Source: step.Source, Do: step.Do, Play: play})
	}
	result.Surprises = append(result.Surprises, seen.surprises(step.Service)...)
	switch {
	case saveErr != nil:
		return len(seen.failed), errors.Join(writeErr, fmt.Errorf("update the undo file: %w", saveErr))
	case writeErr != nil:
		return len(seen.failed), writeErr
	case len(result.Surprises) > 0:
		return len(seen.failed), fmt.Errorf("%s: %w", step.Service, ErrUnexpected)
	}
	return len(seen.failed), nil
}

// note remembers changes that were sent, but not seen yet.
func (r *Runner) note(step Step, plays []history.Play) {
	for _, play := range plays {
		r.done = append(r.done, plan.Change{Service: step.Service, Do: step.Do, Play: play, Unconfirmed: true})
	}
}

// check reads the account until the change is visible, but not more often than reads.
func (r *Runner) check(ctx context.Context, step Step, plays, before []history.Play, reads int) (difference, error) {
	for read := 1; ; read++ {
		library, err := r.Accounts[step.Service].Read(ctx)
		if err != nil {
			return difference{}, fmt.Errorf("check the change: %w", err)
		}
		seen := compare(step.Do, plays, before, library.Plays)
		if read == reads || len(seen.failed)+len(seen.surprises("")) == 0 {
			r.Current[step.Service] = library
			return seen, nil
		}
		if read == 1 {
			r.Say("%s doesn't show the whole change yet. Waiting.\n", step.Service)
		}
		select {
		case <-ctx.Done():
			return difference{}, ctx.Err()
		case <-time.After(pause * cmp.Or(r.Second, time.Second)):
		}
	}
}
