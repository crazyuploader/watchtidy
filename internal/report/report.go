// Package report prints audit results as text or JSON.
package report

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/lipgloss/v2"

	"github.com/crazyuploader/watchtidy/internal/audit"
	"github.com/crazyuploader/watchtidy/internal/history"
)

const (
	shortList = 10
	dayFormat = "2 Jan 2006 15:04"
)

var (
	heading = lipgloss.NewStyle().Bold(true)
	warning = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Yellow)
	faint   = lipgloss.NewStyle().Faint(true)
)

// WholeName is the heading for shows that are completed with no episodes recorded.
const WholeName = "Completed without a single episode"

// Options control the text report.
type Options struct {
	// All shows every title instead of the first ten.
	All      bool
	Location *time.Location
}

// Section is one of a service's lists, with a heading.
type Section struct {
	Name  string
	Items []audit.Item
	// Warn highlights the heading.
	Warn bool
}

// Sections returns the non-empty lists of a service.
func Sections(primary string, s audit.Service) []Section {
	return slices.DeleteFunc([]Section{
		{Name: "Suspect: not on " + primary + ", and only marked in bulk", Items: s.Suspect, Warn: true},
		{Name: "Only on " + s.Name, Items: s.Extra},
		{Name: "Only on " + primary, Items: s.Missing},
		{Name: "Not compared, because no other service knows the ID", Items: s.Unmatched},
	}, func(s Section) bool { return len(s.Items) == 0 })
}

// Group is all the items for one title.
type Group struct {
	Title history.Title
	Items []audit.Item
}

// Count returns "film" or the number of episodes.
func (g Group) Count() string {
	if g.Items[0].Kind == history.Film {
		return "film"
	}
	return Plural(len(g.Items), "episode")
}

// Groups groups items by title, largest first.
func Groups(items []audit.Item) []Group {
	type key struct {
		kind  history.Kind
		title history.Title
	}
	var groups []Group
	at := map[key]int{}
	for _, item := range items {
		k := key{item.Kind, item.Title}
		i, ok := at[k]
		if !ok {
			i = len(groups)
			at[k] = i
			groups = append(groups, Group{Title: item.Title})
		}
		groups[i].Items = append(groups[i].Items, item)
	}
	slices.SortStableFunc(groups, func(a, b Group) int { return cmp.Compare(len(b.Items), len(a.Items)) })
	return groups
}

// JSON writes the whole report as JSON.
func JSON(w io.Writer, r audit.Report) error {
	r.Services = slices.Clone(r.Services)
	for i := range r.Services {
		s := &r.Services[i]
		s.Bulk, s.Whole = notNil(s.Bulk), notNil(s.Whole)
		s.Suspect, s.Extra, s.Missing, s.Unmatched = notNil(s.Suspect), notNil(s.Extra), notNil(s.Missing), notNil(s.Unmatched)
	}
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	return encoder.Encode(r)
}

func notNil[T any](list []T) []T {
	if list == nil {
		return []T{}
	}
	return list
}

// Text writes a readable report, in color if w is a terminal.
func Text(w io.Writer, r audit.Report, o Options) error {
	var b strings.Builder
	for i, s := range r.Services {
		if i > 0 {
			b.WriteString("\n")
		}
		name := s.Name
		if i == 0 {
			name += " (primary)"
		}
		fmt.Fprintf(&b, "%s  %s\n", heading.Render(name), faint.Render(Totals(s)))
		o.marks(&b, s.Bulk)
		sections := Sections(r.Primary, s)
		if i == 0 {
			sections = nil // nothing to compare the primary with
		}
		for _, section := range sections {
			o.section(&b, section)
		}
		o.whole(&b, s.Whole)
		if i > 0 && len(sections) == 0 {
			fmt.Fprintf(&b, "  Has the same films and episodes as %s.\n", r.Primary)
		}
	}
	_, err := lipgloss.Fprint(w, b.String())
	return err
}

// Totals describes the size of a library, such as "2 episodes, 1 film, 3 plays".
func Totals(s audit.Service) string {
	return fmt.Sprintf("%s, %s, %s", Plural(s.Episodes, "episode"), Plural(s.Films, "film"), Plural(s.Plays, "play"))
}

func (o Options) marks(b *strings.Builder, marks []audit.Mark) {
	if len(marks) == 0 {
		return
	}
	marks = slices.Clone(marks)
	slices.SortStableFunc(marks, func(a, b audit.Mark) int { return cmp.Compare(b.Count, a.Count) })
	fmt.Fprintf(b, "  %s\n", Plural(len(marks), "bulk mark"))
	for _, mark := range o.cut(len(marks)) {
		m := marks[mark]
		fmt.Fprintf(b, "    %6s  on %s, %s\n", thousands(m.Count), m.From.In(o.Location).Format(dayFormat), Plural(m.Titles, "title"))
	}
	o.rest(b, len(marks))
}

// List writes one list with its heading.
func List(w io.Writer, s Section, o Options) error {
	var b strings.Builder
	o.section(&b, s)
	_, err := lipgloss.Fprint(w, b.String())
	return err
}

func (o Options) section(b *strings.Builder, s Section) {
	style := heading
	if s.Warn {
		style = warning
	}
	groups := Groups(s.Items)
	fmt.Fprintf(b, "  %s: %s\n", style.Render(s.Name), Summary(s.Items))
	for _, i := range o.cut(len(groups)) {
		count := "film"
		if groups[i].Items[0].Kind == history.Episode {
			count = thousands(len(groups[i].Items))
		}
		fmt.Fprintf(b, "    %6s  %s\n", count, groups[i].Title)
	}
	o.rest(b, len(groups))
}

func (o Options) whole(b *strings.Builder, titles []history.Title) {
	if len(titles) == 0 {
		return
	}
	fmt.Fprintf(b, "  %s: %s\n", heading.Render(WholeName), Plural(len(titles), "show"))
	for _, i := range o.cut(len(titles)) {
		fmt.Fprintf(b, "            %s\n", titles[i])
	}
	o.rest(b, len(titles))
}

// cut returns the indexes to show from a list of this length.
func (o Options) cut(length int) []int {
	if !o.All {
		length = min(length, shortList)
	}
	places := make([]int, length)
	for i := range places {
		places[i] = i
	}
	return places
}

func (o Options) rest(b *strings.Builder, length int) {
	if left := length - shortList; left > 0 && !o.All {
		fmt.Fprintf(b, "            %s\n", faint.Render(fmt.Sprintf("and %s more, use --all to see them", thousands(left))))
	}
}

// Summary counts items, such as "3 episodes of 2 shows, 1 film".
func Summary(items []audit.Item) string {
	films, shows := 0, 0
	for _, g := range Groups(items) {
		if g.Items[0].Kind == history.Film {
			films++
		} else {
			shows++
		}
	}
	var parts []string
	if shows > 0 {
		parts = append(parts, Plural(len(items)-films, "episode")+" of "+Plural(shows, "show"))
	}
	if films > 0 {
		parts = append(parts, Plural(films, "film"))
	}
	return strings.Join(parts, ", ")
}

// Plural returns a count with its word, such as "1 play" or "1,204 plays".
func Plural(n int, word string) string {
	if n != 1 {
		word += "s"
	}
	return thousands(n) + " " + word
}

func thousands(n int) string {
	digits := strconv.Itoa(n)
	for i := len(digits) - 3; i > 0; i -= 3 {
		digits = digits[:i] + "," + digits[i:]
	}
	return digits
}
