// Package output prints a plan: a table for people, JSON Lines for scripts and agents.
package output

import (
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"charm.land/lipgloss/v2"

	"github.com/marekabaffy/prune/internal/plan"
	"github.com/marekabaffy/prune/internal/remove"
)

// schemaVersion is written on every JSON record.
const schemaVersion = 1

// JSON writes one JSON object per item, then one per note.
func JSON(w io.Writer, p *plan.Plan) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	for _, it := range p.Items {
		rec := struct {
			V int `json:"v"`
			plan.Item
		}{schemaVersion, it}
		if err := enc.Encode(rec); err != nil {
			return err
		}
	}
	for _, n := range p.Notes {
		if err := enc.Encode(struct {
			V    int    `json:"v"`
			Note string `json:"note"`
		}{schemaVersion, n}); err != nil {
			return err
		}
	}
	return nil
}

// Table writes the plan for a person: every item, Trim first, then Ask, then Keep.
func Table(w io.Writer, p *plan.Plan, now time.Time) error {
	t := ThemeFor(w)
	if len(p.Items) == 0 {
		fmt.Fprintln(w, t.Dim.Render("No rule found anything on this Mac."))
	}
	var items []plan.Item
	for _, v := range []string{plan.Trim, plan.Ask, plan.Keep} {
		for _, it := range p.Items {
			if it.Verdict == v {
				items = append(items, it)
			}
		}
	}
	ruleW, nameW := len("RULE"), len("FOLDER")
	for _, it := range items {
		ruleW = max(ruleW, lipgloss.Width(it.Rule))
		nameW = max(nameW, lipgloss.Width(Clip(DisplayPath(it), maxName)))
	}
	if len(items) > 0 {
		fmt.Fprintln(w, t.Dim.Render("      "+Pad("RULE", ruleW)+"  "+Pad("FOLDER", nameW)+"  "+PadLeft("SIZE", 8)+"  UNCHANGED"))
	}
	for _, it := range items {
		fmt.Fprintln(w, strings.TrimRight(tableRow(t, it, ruleW, nameW, now), " "))
	}
	for _, n := range p.Notes {
		fmt.Fprintln(w, t.Ask.Render("note: ")+n)
	}
	return nil
}

const maxName = 44

func tableRow(t Theme, it plan.Item, ruleW, nameW int, now time.Time) string {
	name := Clip(DisplayPath(it), maxName)
	size, age := "", ""
	switch {
	case len(it.Run) > 0: // the tool decides; there's no age to show
	case !it.Newest.IsZero():
		age = HumanAge(now.Sub(it.Newest))
	}
	if it.Size > 0 {
		size = HumanSize(it.Size)
	}
	detail := it.Cost
	if it.Verdict == plan.Keep {
		detail = it.Reason
	}
	verdict := map[string]string{plan.Trim: t.Accent.Render("trim"), plan.Ask: t.Ask.Render("ask "), plan.Keep: t.Dim.Render("keep")}[it.Verdict]
	return verdict + "  " + Pad(it.Rule, ruleW) + "  " + t.Dim.Render(Pad(name, nameW)) + "  " + PadLeft(size, 8) + "  " + t.Dim.Render(Pad(age, 9)) + "  " + t.Dim.Render(detail)
}

// DisplayPath is the short name of an item.
func DisplayPath(it plan.Item) string {
	if len(it.Run) > 0 {
		return strings.Join(it.Run, " ")
	}
	if rel, err := filepath.Rel(it.Prefix, it.Path); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
		return rel
	}
	return filepath.Base(it.Path)
}

// HumanSize formats bytes in decimal units, like Finder.
func HumanSize(n int64) string {
	switch {
	case n >= 1e12:
		return fmt.Sprintf("%.1f TB", float64(n)/1e12)
	case n >= 1e9:
		return fmt.Sprintf("%.1f GB", float64(n)/1e9)
	case n >= 1e6:
		return fmt.Sprintf("%.0f MB", float64(n)/1e6)
	case n >= 1e3:
		return fmt.Sprintf("%.0f KB", float64(n)/1e3)
	}
	return fmt.Sprintf("%d B", n)
}

// HumanAge formats how long ago something happened.
func HumanAge(d time.Duration) string {
	switch {
	case d >= 48*time.Hour:
		return fmt.Sprintf("%d days", int(d/(24*time.Hour)))
	case d >= 2*time.Hour:
		return fmt.Sprintf("%d hours", int(d/time.Hour))
	case d >= time.Minute:
		return fmt.Sprintf("%d min", int(d/time.Minute))
	}
	return "now"
}

// Results writes what a trim, apply or list session did.
func Results(w io.Writer, outcomes []remove.Outcome, freeBefore, freeAfter int64, asJSON bool) error {
	if asJSON {
		enc := json.NewEncoder(w)
		enc.SetEscapeHTML(false)
		for _, o := range outcomes {
			if err := enc.Encode(resultRecord(o)); err != nil {
				return err
			}
		}
		return enc.Encode(struct {
			V          int   `json:"v"`
			FreeBefore int64 `json:"free_before"`
			FreeAfter  int64 `json:"free_after"`
		}{schemaVersion, freeBefore, freeAfter})
	}
	t := ThemeFor(w)
	if len(outcomes) == 0 {
		fmt.Fprintln(w, t.Dim.Render("Nothing to remove."))
		return nil
	}
	for _, o := range outcomes {
		fmt.Fprintln(w, ResultLine(t, o))
	}
	fmt.Fprintln(w)
	Summary(w, outcomes, freeBefore, freeAfter)
	return nil
}

// ResultLine is one item's outcome, as a single line.
func ResultLine(t Theme, o remove.Outcome) string {
	line := Glyph(t, o.Result) + " " + o.Item.Rule
	if len(o.Item.Run) == 0 {
		line += t.Dim.Render("  " + Clip(DisplayPath(o.Item), maxName))
	}
	if o.Item.Size > 0 && len(o.Item.Run) == 0 {
		line += "  " + HumanSize(o.Item.Size)
	}
	if o.Reason != "" {
		style := t.Dim
		if o.Failure() {
			style = t.Bad
		}
		line += "  " + style.Render(o.Reason)
	}
	return line
}

// Summary says what a run came to.
func Summary(w io.Writer, outcomes []remove.Outcome, freeBefore, freeAfter int64) {
	t := ThemeFor(w)
	var removed int64
	folders, commands, problems := 0, 0, 0
	for _, o := range outcomes {
		switch {
		case o.Result == remove.Removed:
			removed += o.Item.Size
			folders++
		case o.Result == remove.Ran:
			commands++
		case o.Failure():
			problems++
		}
	}
	var parts []string
	if folders > 0 {
		parts = append(parts, fmt.Sprintf("Removed %s (%s)", Plural(folders, "folder"), HumanSize(removed)))
	}
	if commands > 0 {
		parts = append(parts, "ran "+Plural(commands, "command"))
	}
	if problems > 0 {
		parts = append(parts, t.Bad.Render(Plural(problems, "problem")))
	}
	if len(parts) == 0 {
		parts = append(parts, "Nothing removed")
	}
	fmt.Fprintf(w, "%s. %s\n", strings.Join(parts, ", "), t.Dim.Render(fmt.Sprintf("Free space %s → %s", HumanSize(freeBefore), HumanSize(freeAfter))))
}

// Glyph is the mark for an item's result.
func Glyph(t Theme, result string) string {
	switch result {
	case remove.Removed, remove.Ran:
		return t.Good.Render("✓")
	case remove.Failed, remove.Stuck:
		return t.Bad.Render("✗")
	}
	return t.Dim.Render("–")
}

type resultRec struct {
	V          int      `json:"v"`
	Rule       string   `json:"rule"`
	Path       string   `json:"path,omitempty"`
	Run        []string `json:"run,omitempty"`
	Result     string   `json:"result"`
	Reason     string   `json:"reason,omitempty"`
	Size       int64    `json:"size,omitempty"`
	FreeBefore int64    `json:"free_before,omitempty"`
	FreeAfter  int64    `json:"free_after,omitempty"`
}

func resultRecord(o remove.Outcome) resultRec {
	return resultRec{schemaVersion, o.Item.Rule, o.Item.Path, o.Item.Run, o.Result, o.Reason, o.Item.Size, o.FreeBefore, o.FreeAfter}
}
