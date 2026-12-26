// Package plan writes the differences between services to a file, so that the user can
// decide what should happen to each of them.
package plan

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/crazyuploader/watchtidy/internal/audit"
	"github.com/crazyuploader/watchtidy/internal/history"
	"github.com/crazyuploader/watchtidy/internal/report"
)

const (
	version = 2
	unknown = "unknown"
)

const header = `This plan lists differences between your services. Making it changed nothing.

Each group lists plays that one service has and another one doesn't. Set "do" to what
should happen to the whole group:

  nothing   leave it alone
  remove    remove these plays from the service in "found_on"
  copy      add these plays to the service in "not_on"

To leave something out, delete its line, or the whole title. If you copy plays, you can
change their dates, or use "unknown". Don't change the IDs and episode numbers.`

const undoHeader = `This file reverses changes that watchtidy made. Use it with: watchtidy undo FILE

You can delete titles or lines that you don't want to reverse.`

// Action is what should happen to a group.
type Action string

// The user picks one of these. Every group starts with Nothing, because only the user
// knows which plays are real.
const (
	Nothing Action = "nothing"
	Remove  Action = "remove"
	Copy    Action = "copy"
)

// File is a whole plan.
type File struct {
	Version int `yaml:"version"`
	// Undo marks a file that reverses changes. Only the undo command accepts it.
	Undo   bool    `yaml:"undo,omitempty"`
	Groups []Group `yaml:"groups"`
}

// Group is a set of plays that probably have the same origin.
type Group struct {
	Found  string  `yaml:"found"`
	On     string  `yaml:"found_on,omitempty"`
	NotOn  string  `yaml:"not_on,omitempty"`
	Do     Action  `yaml:"do"`
	Titles []Title `yaml:"titles"`
}

// Title is a show or a film with its plays.
type Title struct {
	Show  string `yaml:"show,omitempty"`
	Film  string `yaml:"film,omitempty"`
	Note  string `yaml:"note,omitempty"`
	IDs   IDs    `yaml:"ids,flow"`
	Plays []Play `yaml:"plays"`
}

// Play is one line in the file.
type Play struct {
	// Episode is empty if its number means nothing on other services.
	Episode string `yaml:"episode,omitempty"`
	// Native is set if SIMKL numbers the episode differently.
	Native string `yaml:"native,omitempty"`
	TVDB   bool   `yaml:"tvdb_numbering,omitempty"`
	Date   Date   `yaml:"date"`
	ID     int64  `yaml:"play,omitempty"`
	IDs    IDs    `yaml:"ids,omitempty,flow"`
}

// IDs are the same as in the history package.
type IDs struct {
	Trakt int64  `yaml:"trakt,omitempty"`
	TMDB  int64  `yaml:"tmdb,omitempty"`
	TVDB  int64  `yaml:"tvdb,omitempty"`
	SIMKL int64  `yaml:"simkl,omitempty"`
	IMDB  string `yaml:"imdb,omitempty"`
}

// Date is a watch date. The zero time is written as "unknown".
type Date struct {
	at    time.Time
	given bool // whether the file has a date at all
}

// MarshalYAML implements yaml.Marshaler.
func (d Date) MarshalYAML() (any, error) {
	if d.at.IsZero() {
		return unknown, nil
	}
	return d.at.UTC(), nil
}

// New returns a plan for everything that differs. The names of the groups show dates
// in the given time zone.
func New(r audit.Report, location *time.Location) File {
	file := File{Version: version}
	for _, s := range r.Services[1:] {
		theirs := slices.Concat(s.Suspect, s.Extra)
		for i, mark := range s.Bulk {
			items := inMark(s, i)
			name := "Marked in bulk on " + mark.From.In(location).Format("2 Jan 2006 15:04")
			file.add(name, s.Name, r.Primary, items, s.Missing)
		}
		file.add("Not only marked in bulk", s.Name, r.Primary, s.Extra, s.Missing)
		file.add("Missing on "+s.Name, r.Primary, s.Name, s.Missing, theirs)
	}
	return file
}

// inMark returns the suspect items of one bulk mark, with only the plays from it.
func inMark(s audit.Service, mark int) []audit.Item {
	var items []audit.Item
	for _, item := range s.Suspect {
		item.Plays = slices.DeleteFunc(slices.Clone(item.Plays), func(v audit.Viewing) bool { return s.MarkOf(v) != mark })
		if len(item.Plays) > 0 {
			items = append(items, item)
		}
	}
	return items
}

func (f *File) add(name, on, notOn string, items, opposite []audit.Item) {
	if len(items) == 0 {
		return
	}
	group := Group{Found: fmt.Sprintf("%s (%s)", name, report.Summary(items)), On: on, NotOn: notOn, Do: Nothing}
	for _, g := range report.Groups(items) {
		title := Title{IDs: IDs(g.Title.IDs), Note: note(g.Items[0], opposite, notOn)}
		if g.Items[0].Kind == history.Film {
			title.Film = g.Title.String()
		} else {
			title.Show = g.Title.String()
		}
		for _, item := range g.Items {
			title.Plays = append(title.Plays, plays(item)...)
		}
		group.Titles = append(group.Titles, title)
	}
	f.Groups = append(f.Groups, group)
}

func plays(item audit.Item) []Play {
	lines := make([]Play, 0, len(item.Plays))
	for _, play := range item.Plays {
		lines = append(lines, line(history.Play{
			Kind: item.Kind, Number: item.Number, Native: item.Native, EpisodeIDs: item.EpisodeIDs, At: play.At, ID: play.ID,
		}))
	}
	return lines
}

func line(play history.Play) Play {
	line := Play{IDs: IDs(play.EpisodeIDs), Date: Date{at: play.At, given: true}, ID: play.ID}
	if play.Kind == history.Film {
		return line
	}
	if !play.Number.Own {
		line.Episode, line.TVDB = play.Number.String(), play.Number.TVDB
	}
	if play.Native != (history.Number{}) && play.Native.String() != line.Episode {
		line.Native = play.Native.String()
	}
	return line
}

// note warns about a title that is also in the opposite list. Services sometimes file
// or number the same thing differently, and then both entries are right.
func note(item audit.Item, opposite []audit.Item, on string) string {
	for _, other := range opposite {
		sameIMDB := item.Title.IDs.IMDB != "" && item.Title.IDs.IMDB == other.Title.IDs.IMDB
		sameKind := item.Kind == other.Kind && slices.ContainsFunc(item.Title.ShowKeys(), func(key string) bool {
			return slices.Contains(other.Title.ShowKeys(), key)
		})
		if sameIMDB || sameKind {
			return fmt.Sprintf("%s also has plays of %q that are missing here. They may be the same ones, filed differently.", on, other.Title)
		}
	}
	return ""
}

// Write writes the plan as YAML, with one line for each play.
func (f File) Write(w io.Writer) error {
	var root yaml.Node
	if err := root.Encode(f); err != nil {
		return fmt.Errorf("encode the plan: %w", err)
	}
	for _, group := range value(&root, "groups").Content {
		if do := value(group, "do"); !f.Undo {
			do.LineComment = fmt.Sprintf("nothing, remove (from %s) or copy (to %s)", value(group, "found_on").Value, value(group, "not_on").Value)
		}
		for _, title := range value(group, "titles").Content {
			for _, play := range value(title, "plays").Content {
				play.Style = yaml.FlowStyle
				if date := value(play, "date"); date.Value != unknown {
					date.Tag, date.Style = "!!timestamp", 0 // no quotes
				}
			}
		}
	}
	text := header
	if f.Undo {
		text = undoHeader
	}
	for line := range strings.Lines(text + "\n") {
		if _, err := io.WriteString(w, strings.TrimRight("# "+line, " \n")+"\n"); err != nil {
			return fmt.Errorf("write the plan: %w", err)
		}
	}
	encoder := yaml.NewEncoder(w)
	encoder.SetIndent(2)
	if err := encoder.Encode(&root); err != nil {
		return fmt.Errorf("write the plan: %w", err)
	}
	return encoder.Close()
}

// value returns the value of a key that is always there.
func value(mapping *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			return mapping.Content[i+1]
		}
	}
	return &yaml.Node{}
}
