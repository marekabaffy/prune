package picker

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/marekabaffy/prune/internal/plan"
)

var now = time.Now()

func sample() *plan.Plan {
	return &plan.Plan{Items: []plan.Item{
		{Rule: "emu", Path: "/h/emu/a.avd", Prefix: "/h/emu", Verdict: plan.Ask, Size: 15e9, Newest: now.Add(-61 * 24 * time.Hour), Cost: "apps and data"},
		{Rule: "emu", Path: "/h/emu/b.avd", Prefix: "/h/emu", Verdict: plan.Ask, Size: 5e9, Newest: now.Add(-40 * 24 * time.Hour), Cost: "apps and data"},
		{Rule: "dd", Path: "/h/dd/proj", Prefix: "/h/dd", Verdict: plan.Trim, Size: 2e9, Newest: now.Add(-9 * 24 * time.Hour)},
		{Rule: "docker", Run: []string{"docker", "prune", "-f"}, Verdict: plan.Trim, Cost: "a slower build"},
		{Rule: "kept", Path: "/h/k", Verdict: plan.Keep, Reason: "changed within 7d"},
	}}
}

func model(t *testing.T) *Model {
	t.Helper()
	m := New(Config{Now: func() time.Time { return now }, Free: func() int64 { return 100e9 }})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.Update(scanDoneMsg{sample()})
	return m
}

func press(m *Model, keys ...string) tea.Cmd {
	var cmd tea.Cmd
	for _, k := range keys {
		var msg tea.KeyPressMsg
		switch k {
		case "up":
			msg = tea.KeyPressMsg{Code: tea.KeyUp}
		case "down":
			msg = tea.KeyPressMsg{Code: tea.KeyDown}
		case "enter":
			msg = tea.KeyPressMsg{Code: tea.KeyEnter}
		case "esc":
			msg = tea.KeyPressMsg{Code: tea.KeyEscape}
		case "ctrl+c":
			msg = tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
		case " ":
			msg = tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}
		default:
			msg = tea.KeyPressMsg{Code: []rune(k)[0], Text: k}
		}
		_, cmd = m.Update(msg)
	}
	return cmd
}

func chosen(m *Model) string {
	var out []string
	for _, it := range m.chosen() {
		out = append(out, it.Rule+":"+it.Path)
	}
	return strings.Join(out, ",")
}

func TestTrimStartsTickedAskDoesnt(t *testing.T) {
	if got := chosen(model(t)); got != "docker:,dd:/h/dd/proj" {
		t.Errorf("chosen = %s", got)
	}
}

func TestLooksLikeAStandardCheckboxList(t *testing.T) {
	v := model(t).view()
	for _, want := range []string{"Select what to clean", "100.0 GB free", "Trim", "Ask", "> [x] docker", "[x] dd", "[ ] emu", "proj", "a.avd", "docker prune", "9 days", "61 days",
		"↑/↓ move", "space select", "a all", "enter continue", "q quit"} {
		if !strings.Contains(v, want) {
			t.Errorf("missing %q in:\n%s", want, v)
		}
	}
	if strings.Index(v, "Trim") > strings.Index(v, "Ask") {
		t.Errorf("Trim should come first:\n%s", v)
	}
}

func TestKeptItemsAreNotListed(t *testing.T) {
	v := model(t).view()
	if strings.Contains(v, "/h/k") || strings.Contains(v, "Kept") {
		t.Errorf("kept items belong in prune -n:\n%s", v)
	}
}

func TestEveryFolderIsItsOwnRow(t *testing.T) {
	m := model(t)
	press(m, "down", "down", "down", " ") // past the emu group's line to its first folder
	got := chosen(m)
	if !strings.Contains(got, "emu:/h/emu/a.avd") || strings.Contains(got, "emu:/h/emu/b.avd") {
		t.Errorf("chosen = %s", got)
	}
}

func TestCostAppearsOnlyOnTheFocusedRow(t *testing.T) {
	m := model(t)
	if strings.Contains(m.view(), "apps and data") {
		t.Errorf("cost shown before focus:\n%s", m.view())
	}
	press(m, "down", "down")
	if n := strings.Count(m.view(), "apps and data"); n != 1 {
		t.Errorf("cost shown %d times:\n%s", n, m.view())
	}
}

func TestScanShowsASpinnerLine(t *testing.T) {
	m := New(Config{Now: func() time.Time { return now }})
	m.Update(scanRuleMsg{"swiftpm", 2, 40})
	v := m.view()
	for _, want := range []string{"Scanning", "swiftpm", "(3/40)"} {
		if !strings.Contains(v, want) {
			t.Errorf("missing %q in %q", want, v)
		}
	}
	if strings.Contains(v, "\n") {
		t.Errorf("the scan should be one line: %q", v)
	}
}

func TestQuittingDuringTheScanCancelsIt(t *testing.T) {
	m := New(Config{Now: func() time.Time { return now }})
	press(m, "q")
	if m.ctx.Err() == nil || m.phase != finished {
		t.Errorf("phase %d, ctx %v", m.phase, m.ctx.Err())
	}
}

func TestNothingToChooseEndsWithNoList(t *testing.T) {
	m := New(Config{Now: func() time.Time { return now }})
	_, cmd := m.Update(scanDoneMsg{&plan.Plan{}})
	if cmd == nil || m.phase != finished || m.view() != "" {
		t.Fatalf("phase %d view %q", m.phase, m.view())
	}
}

func TestNothingHappensWithoutConfirming(t *testing.T) {
	for _, keys := range [][]string{{}, {"enter"}, {"enter", "n"}, {"enter", "enter"}, {"enter", "esc"}, {"q"}, {"esc"}, {"ctrl+c"}, {"enter", "ctrl+c"}} {
		m := model(t)
		press(m, keys...)
		if m.result.Chosen != nil {
			t.Errorf("%v chose something", keys)
		}
	}
}

func TestConfirmPromptIsTheStandardOne(t *testing.T) {
	m := model(t)
	press(m, "a", "enter")
	if v := m.view(); !strings.Contains(v, "Clean 4 items, 22.0 GB? [y/N]") {
		t.Errorf("%s", v)
	}
}

func TestEnterAtTheConfirmIsNo(t *testing.T) {
	m := model(t)
	press(m, "enter", "enter")
	if m.phase != choosing {
		t.Errorf("phase %d", m.phase)
	}
}

func TestYEndsTheListWithWhatWasChosen(t *testing.T) {
	for _, y := range []string{"y", "Y"} {
		m := model(t)
		cmd := press(m, "enter", y)
		if m.phase != finished || cmd == nil || len(m.result.Chosen) != 2 {
			t.Errorf("%s: phase %d chosen %d", y, m.phase, len(m.result.Chosen))
		}
		for _, it := range m.result.Chosen {
			if it.Verdict != plan.Trim {
				t.Errorf("%s: chose %+v, which wasn't ticked", y, it)
			}
		}
		if m.view() != "" {
			t.Errorf("the list should leave the screen to the results: %q", m.view())
		}
	}
}

func TestSpaceTogglesTheRowUnderTheCursor(t *testing.T) {
	m := model(t)
	press(m, "down", " ")
	if strings.Contains(chosen(m), "dd:") {
		t.Errorf("chosen = %s", chosen(m))
	}
	press(m, " ")
	if !strings.Contains(chosen(m), "dd:") {
		t.Errorf("chosen = %s", chosen(m))
	}
}

func TestAllTogglesEverything(t *testing.T) {
	m := model(t)
	press(m, "a")
	if n, _ := m.totals(); n != 4 {
		t.Errorf("a ticked %d", n)
	}
	press(m, "a")
	if n, _ := m.totals(); n != 0 {
		t.Errorf("a again left %d", n)
	}
	press(m, "enter")
	if m.phase != choosing {
		t.Error("asked to confirm an empty choice")
	}
}

func TestCursorStopsAtTheEnds(t *testing.T) {
	m := model(t)
	press(m, "up", "up")
	if m.cursor != 0 {
		t.Errorf("cursor = %d", m.cursor)
	}
	press(m, "down", "down", "down", "down", "down", "down")
	if m.cursor != len(m.lines)-1 {
		t.Errorf("cursor = %d", m.cursor)
	}
}

func TestLongListsScrollAndShowWhereYouAre(t *testing.T) {
	var many []plan.Item
	for i := 0; i < 60; i++ {
		many = append(many, plan.Item{Rule: fmt.Sprintf("r%02d", i), Path: fmt.Sprintf("/h/x/%02d", i), Prefix: "/h/x", Verdict: plan.Trim, Size: 1e9})
	}
	m := New(Config{Now: func() time.Time { return now }})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 60})
	m.Update(scanDoneMsg{&plan.Plan{Items: many}})
	for i := 0; i < 40; i++ {
		press(m, "down")
	}
	v := m.view()
	if lines := strings.Count(v, "\n") + 1; lines > maxRows+7 {
		t.Errorf("%d lines: a tall window shouldn't get a taller list", lines)
	}
	if !strings.Contains(v, "r40") || strings.Contains(v, "r00") {
		t.Errorf("didn't scroll to the cursor:\n%s", v)
	}
	if !strings.Contains(v, "UNCHANGED") {
		t.Errorf("the column headings should stay when the list scrolls:\n%s", v)
	}
	if !strings.Contains(v, "(41/60)") {
		t.Errorf("no position shown:\n%s", v)
	}
}

func TestShortListsDontShowAPosition(t *testing.T) {
	if strings.Contains(model(t).view(), "/4)") {
		t.Errorf("%s", model(t).view())
	}
}

func TestRowsFitTheWindow(t *testing.T) {
	for _, width := range []int{200, 100, 80, 60, 50, 40} {
		m := New(Config{Now: func() time.Time { return now }, Free: func() int64 { return 1e9 }})
		m.Update(tea.WindowSizeMsg{Width: width, Height: 30})
		m.Update(scanDoneMsg{sample()})
		press(m, "down", "down")
		for _, line := range strings.Split(m.view(), "\n") {
			if w := lipgloss.Width(line); w > width {
				t.Errorf("width %d: a line of %d: %q", width, w, line)
			}
		}
	}
}

func TestNumbersSitNextToNamesInAWideWindow(t *testing.T) {
	m := New(Config{Now: func() time.Time { return now }})
	m.Update(tea.WindowSizeMsg{Width: 240, Height: 30})
	m.Update(scanDoneMsg{sample()})
	for _, line := range strings.Split(m.view(), "\n") {
		if w := lipgloss.Width(line); w > 72 {
			t.Errorf("a line %d wide: %q", w, line)
		}
	}
}

func TestLongNamesAreCutInAWideWindow(t *testing.T) {
	long := strings.Repeat("a", 120)
	m := New(Config{Now: func() time.Time { return now }})
	m.Update(tea.WindowSizeMsg{Width: 240, Height: 30})
	m.Update(scanDoneMsg{&plan.Plan{Items: []plan.Item{{Rule: "r", Path: "/h/x/" + long, Prefix: "/h/x", Verdict: plan.Trim, Size: 1e9}}}})
	row := strings.Split(m.view(), "\n")[4]
	if strings.Contains(row, long) || !strings.Contains(row, "…") {
		t.Errorf("%s", row)
	}
}

func TestColumnHeadingsLineUpWithTheColumns(t *testing.T) {
	v := model(t).view()
	lines := strings.Split(v, "\n")
	var heading, row string
	for _, l := range lines {
		if strings.Contains(l, "RULE") {
			heading = l
		}
		if strings.Contains(l, " dd ") {
			row = l
		}
	}
	if heading == "" || row == "" {
		t.Fatalf("%s", v)
	}
	for _, c := range []struct{ head, cell string }{{"RULE", "dd"}, {"WHAT", "proj"}} {
		if a, b := strings.Index(heading, c.head), strings.Index(row, c.cell); a != b {
			t.Errorf("%s at %d, %s at %d:\n%s\n%s", c.head, a, c.cell, b, heading, row)
		}
	}
	for _, c := range []struct{ head, cell string }{{"SIZE", "2.0 GB"}, {"UNCHANGED", "9 days"}} {
		a, b := strings.Index(heading, c.head)+len(c.head), strings.Index(row, c.cell)+len(c.cell)
		if a != b {
			t.Errorf("%s ends at %d, %s at %d:\n%s\n%s", c.head, a, c.cell, b, heading, row)
		}
	}
}

func TestCommandsComeFirstThenBiggest(t *testing.T) {
	m := New(Config{Now: func() time.Time { return now }})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.Update(scanDoneMsg{&plan.Plan{Items: []plan.Item{
		{Rule: "small", Path: "/h/s", Verdict: plan.Ask, Size: 1e6},
		{Rule: "second", Run: []string{"b"}, Verdict: plan.Ask},
		{Rule: "big", Path: "/h/b", Verdict: plan.Ask, Size: 9e9},
		{Rule: "third", Run: []string{"c"}, Verdict: plan.Ask},
	}}})
	var got []string
	for _, e := range m.entries {
		got = append(got, e.item.Rule)
	}
	if s := strings.Join(got, ","); s != "second,third,big,small" {
		t.Errorf("order = %s", s)
	}
}

func TestTheHighlightedRowSaysWhatItDoes(t *testing.T) {
	m := New(Config{Now: func() time.Time { return now }, Home: "/h"})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.Update(scanDoneMsg{&plan.Plan{Items: []plan.Item{
		{Rule: "idle", Run: []string{"tool", "prune"}, Verdict: plan.Trim, Cost: "a slower build"},
		{Rule: "good", Run: []string{"other"}, Verdict: plan.Trim},
		{Rule: "f", Path: "/h/cache/x", Prefix: "/h/cache", Verdict: plan.Ask, Size: 1e9},
	}}})
	for _, want := range []string{"tool prune", "Costs: a slower build"} {
		if !strings.Contains(m.view(), want) {
			t.Errorf("missing %q in:\n%s", want, m.view())
		}
	}
	press(m, "down")
	if v := m.view(); !strings.Contains(v, "other") {
		t.Errorf("%s", v)
	}
	press(m, "down")
	v := m.view()
	if !strings.Contains(v, "~/cache/x") {
		t.Errorf("%s", v)
	}
	if strings.Contains(v, "Last run") {
		t.Errorf("a folder's size is already known; the log adds nothing:\n%s", v)
	}
}

func TestTheListDoesntJumpAsTheCursorMoves(t *testing.T) {
	m := model(t)
	before := strings.Count(m.view(), "\n")
	press(m, "down", "down")
	if after := strings.Count(m.view(), "\n"); after != before {
		t.Errorf("%d lines became %d", before, after)
	}
}

func TestALongCommandWrapsInANarrowWindow(t *testing.T) {
	m := New(Config{Now: func() time.Time { return now }})
	m.Update(tea.WindowSizeMsg{Width: 40, Height: 30})
	m.Update(scanDoneMsg{&plan.Plan{Items: []plan.Item{{Rule: "r", Run: []string{"docker", "builder", "prune", "--filter", "until=72h", "--reserved-space", "10GB"}, Verdict: plan.Trim}}}})
	v := m.view()
	if !strings.Contains(v, "--reserved-space") || !strings.Contains(v, "10GB") {
		t.Errorf("the end of the command is lost:\n%s", v)
	}
	for _, l := range strings.Split(v, "\n") {
		if w := lipgloss.Width(l); w > 40 {
			t.Errorf("%d columns wide: %q", w, l)
		}
	}
}

func TestAShortWindowDropsTheDetailBeforeTheRows(t *testing.T) {
	m := model(t)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 10})
	if strings.Contains(m.view(), "Costs:") {
		t.Errorf("%s", m.view())
	}
}

func TestARulesFoldersAreGroupedUnderOneLine(t *testing.T) {
	m := model(t)
	v := m.view()
	lines := strings.Split(v, "\n")
	var group, child int
	for i, l := range lines {
		if strings.Contains(l, "[ ] emu") {
			group = i
		}
		if strings.Contains(l, "a.avd") {
			child = i
		}
	}
	if group == 0 || child != group+1 || !strings.Contains(lines[group], "2 folders") || !strings.Contains(lines[group], "20.0 GB") {
		t.Fatalf("no group line above the folders:\n%s", v)
	}
	if strings.Contains(lines[child], "emu") || strings.Index(lines[child], "[ ]") != strings.Index(lines[group], "emu") {
		t.Errorf("a folder should sit in under its group, without the rule's name:\n%s", v)
	}
	if strings.Count(v, "dd") != 1 {
		t.Errorf("a rule with one folder gets no group line:\n%s", v)
	}
}

func TestSpaceOnAGroupTicksAllItsFolders(t *testing.T) {
	m := model(t)
	press(m, "down", "down", " ")
	if got := chosen(m); !strings.Contains(got, "a.avd") || !strings.Contains(got, "b.avd") {
		t.Fatalf("chosen = %s", got)
	}
	press(m, " ")
	if got := chosen(m); strings.Contains(got, "avd") {
		t.Fatalf("a second press should untick them: %s", got)
	}
	press(m, "down", " ") // a.avd alone
	if v := m.view(); !strings.Contains(v, "[-] emu") {
		t.Errorf("a partly ticked group should show [-]:\n%s", v)
	}
	press(m, "up", " ") // a partly ticked group becomes all ticked
	if got := chosen(m); !strings.Contains(got, "a.avd") || !strings.Contains(got, "b.avd") {
		t.Errorf("chosen = %s", got)
	}
}

func TestTheBiggestRuleComesFirst(t *testing.T) {
	m := New(Config{Now: func() time.Time { return now }})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.Update(scanDoneMsg{&plan.Plan{Items: []plan.Item{
		{Rule: "one", Path: "/h/o", Verdict: plan.Ask, Size: 5e9},
		{Rule: "many", Path: "/h/m/1", Verdict: plan.Ask, Size: 3e9},
		{Rule: "many", Path: "/h/m/2", Verdict: plan.Ask, Size: 4e9},
	}}})
	var got []string
	for _, e := range m.entries {
		got = append(got, e.item.Path)
	}
	if s := strings.Join(got, ","); s != "/h/m/2,/h/m/1,/h/o" {
		t.Errorf("order = %s", s)
	}
}
