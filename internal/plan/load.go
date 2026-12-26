package plan

import (
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/crazyuploader/watchtidy/internal/history"
)

// Change is one play that should be removed from a service or added to it.
type Change struct {
	Service string
	// Source is where a play that should be added comes from. It can be empty.
	Source string
	Do     Action
	Play   history.Play
	// Unconfirmed means that the change was sent, but nobody saw the result.
	Unconfirmed bool
	// Unplanned means that the play showed up during the change. The user may have
	// watched it, so undo doesn't touch it unless the user says so.
	Unplanned bool
}

var numberFormat = regexp.MustCompile(`^S(\d{1,5})E(\d{1,5})$`)

// Load reads a plan that the user may have edited. It accepts nothing that it doesn't
// fully understand, because the plan is about to change real accounts.
func Load(r io.Reader) (File, error) {
	var f File
	decoder := yaml.NewDecoder(r)
	decoder.KnownFields(true)
	if err := decoder.Decode(&f); err != nil {
		if errors.Is(err, io.EOF) {
			return File{}, errors.New("the file is empty")
		}
		return File{}, err
	}
	if !errors.Is(decoder.Decode(new(any)), io.EOF) {
		return File{}, errors.New("the file has more than one document")
	}
	if f.Version != version {
		return File{}, fmt.Errorf("it has version %d and this watchtidy needs version %d. Make a new one with: watchtidy plan", f.Version, version)
	}
	for i, group := range f.Groups {
		if err := group.check(f.Undo); err != nil {
			return File{}, fmt.Errorf("group %d (%s): %w", i+1, history.Clean(group.Found), err)
		}
	}
	return f, nil
}

func (g Group) check(undo bool) error {
	switch g.Do {
	case Nothing, Remove, Copy:
	default:
		return fmt.Errorf("do is %q, use nothing, remove or copy", g.Do)
	}
	target, other := g.target()
	missing := undo && other == "" // an undo file only names the service that changes
	if !known(target) || (!known(other) && !missing) {
		return fmt.Errorf("found_on is %q and not_on is %q, use Trakt, SIMKL or MDBList", g.On, g.NotOn)
	}
	if target == other {
		return errors.New("found_on and not_on are the same service")
	}
	for _, title := range g.Titles {
		if (title.Show == "") == (title.Film == "") {
			return errors.New("a title needs either show or film")
		}
		if title.IDs == (IDs{}) {
			return fmt.Errorf("%s has no ids", title.name())
		}
		if len(title.Plays) == 0 {
			return fmt.Errorf("%s has no plays. Delete the whole title to leave it out", title.name())
		}
		for _, play := range title.Plays {
			if _, err := title.play(play); err != nil {
				return fmt.Errorf("%s: %w", title.name(), err)
			}
		}
	}
	return nil
}

func known(service string) bool {
	return service == "Trakt" || service == "SIMKL" || service == "MDBList"
}

// target returns the service that the group changes, and the other one.
func (g Group) target() (string, string) {
	if g.Do == Copy {
		return g.NotOn, g.On
	}
	return g.On, g.NotOn
}

func (t Title) name() string { return history.Clean(t.Show + t.Film) }

// play is the reverse of lines.
func (t Title) play(p Play) (history.Play, error) {
	play := history.Play{
		Kind: history.Film, Title: history.Title{Name: t.name(), IDs: history.IDs(t.IDs)},
		At: p.Date.at, ID: p.ID, EpisodeIDs: history.IDs(p.IDs),
	}
	if !p.Date.given {
		return play, errors.New(`a play has no date. Use "unknown" if you don't know it`)
	}
	if p.Date.at.After(time.Now().Add(24 * time.Hour)) {
		return play, fmt.Errorf("the date %s is in the future", p.Date.at.Format(time.DateOnly))
	}
	if t.Film != "" {
		if p.Episode != "" || p.Native != "" {
			return play, errors.New("a film can't have an episode number")
		}
		return play, nil
	}
	play.Kind = history.Episode
	if p.Episode == "" && p.Native == "" {
		return play, errors.New("a play has no episode number")
	}
	for text, number := range map[*string]*history.Number{&p.Episode: &play.Number, &p.Native: &play.Native} {
		if *text == "" {
			continue
		}
		match := numberFormat.FindStringSubmatch(*text)
		if match == nil {
			return play, fmt.Errorf("%q is not an episode number like S01E02", history.Clean(*text))
		}
		number.Season, _ = strconv.Atoi(match[1])
		number.Episode, _ = strconv.Atoi(match[2])
	}
	if p.Episode == "" {
		play.Number, play.Number.Own = play.Native, true
	}
	play.Number.TVDB = p.TVDB
	if p.Native == "" && t.IDs.SIMKL > 0 { // it is only written when it differs
		play.Native = history.Number{Season: play.Number.Season, Episode: play.Number.Episode}
	}
	return play, nil
}

// Changes returns what the user selected.
func (f File) Changes() []Change {
	var changes []Change
	for _, group := range f.Groups {
		if group.Do == Nothing {
			continue
		}
		target, source := group.target()
		if group.Do == Remove {
			source = ""
		}
		for _, title := range group.Titles {
			for _, line := range title.Plays {
				if play, err := title.play(line); err == nil { // Load checked it
					changes = append(changes, Change{Service: target, Source: source, Do: group.Do, Play: play})
				}
			}
		}
	}
	return changes
}

// Undo returns the plan that reverses changes that were made.
func Undo(done []Change) File {
	file := File{Version: version, Undo: true}
	for _, change := range done {
		group := Group{Found: "Added by watchtidy", On: change.Service, Do: Remove}
		switch {
		case change.Do == Remove && change.Unconfirmed:
			group = Group{Found: "Maybe removed by watchtidy, but the service didn't show it", NotOn: change.Service, Do: Copy}
		case change.Do == Remove:
			group = Group{Found: "Removed by watchtidy", NotOn: change.Service, Do: Copy}
		case change.Unplanned:
			group.Found, group.Do = "Appeared during the change, but not from your plan. Set do to remove if you didn't watch it", Nothing
		case change.Unconfirmed:
			group.Found = "Maybe added by watchtidy, but the service didn't show it"
		}
		at := slices.IndexFunc(file.Groups, func(g Group) bool {
			return g.Found == group.Found && g.On == group.On && g.NotOn == group.NotOn
		})
		if at < 0 {
			at = len(file.Groups)
			file.Groups = append(file.Groups, group)
		}
		file.Groups[at].put(change.Play)
	}
	return file
}

func (g *Group) put(play history.Play) {
	title := Title{IDs: IDs(play.Title.IDs)}
	if play.Kind == history.Film {
		title.Film = play.Title.String()
	} else {
		title.Show = play.Title.String()
	}
	for i := range g.Titles {
		if t := &g.Titles[i]; t.IDs == title.IDs && t.Show == title.Show && t.Film == title.Film {
			t.Plays = append(t.Plays, line(play))
			return
		}
	}
	title.Plays = []Play{line(play)}
	g.Titles = append(g.Titles, title)
}

// UnmarshalYAML implements yaml.Unmarshaler.
func (d *Date) UnmarshalYAML(node *yaml.Node) error {
	d.given = true
	if node.Value == unknown {
		return nil
	}
	for _, format := range []string{time.RFC3339, "2006-01-02 15:04", time.DateOnly} {
		if at, err := time.Parse(format, node.Value); err == nil {
			d.at = at.UTC()
			return nil
		}
	}
	return fmt.Errorf("line %d: %q is not a date like 2025-03-14T09:30:12Z or unknown", node.Line, history.Clean(node.Value))
}
