// Package picker is plain `prune` in a terminal: a spinner while it scans, then a checkbox list
// like the ones gh and npm show. It only chooses: the caller cleans what was chosen once the list
// has closed, the same way trim and apply do.
package picker

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/marekabaffy/prune/internal/output"
	"github.com/marekabaffy/prune/internal/plan"
)

// Config is what the picker needs from the outside world.
type Config struct {
	Now  func() time.Time
	Home string // shortened to ~ in the line under the list
	Free func() int64
	Scan func(ctx context.Context, onRule func(name string, index, total int)) *plan.Plan
}

// Result is how a session ended: the scan, and what was confirmed for cleaning (none when the
// list was quit).
type Result struct {
	Plan   *plan.Plan
	Chosen []plan.Item
}

type phase int

const (
	scanning phase = iota
	choosing
	confirming
	finished
)

type entry struct {
	item    plan.Item
	checked bool
}

// line is one row of the list. It's a single item (entries[from]), or a group: the line above a
// rule's two or more folders, which ticks them all (entries[from:to]). A group's folders follow
// it as lines of their own, marked child.
type line struct {
	from, to int
	group    bool
	child    bool
}

// Model is the program's state.
type Model struct {
	cfg  Config
	t    output.Theme
	send func(tea.Msg)

	phase  phase
	width  int
	height int
	spin   int
	free   int64

	ctx      context.Context
	cancel   context.CancelFunc
	scanRule string
	scanDone int
	scanN    int

	entries []entry // Trim first, then Ask; in each, commands in file order, then biggest rules first
	lines   []line  // what the list shows, in the order of entries
	cursor  int     // an index into lines

	result Result
}

type (
	tickMsg     struct{}
	scanRuleMsg struct {
		name string
		i, n int
	}
	scanDoneMsg struct{ plan *plan.Plan }
)

// New creates the program in its scanning state.
func New(cfg Config) *Model {
	ctx, cancel := context.WithCancel(context.Background())
	m := &Model{cfg: cfg, t: output.ThemeFor(os.Stdout), ctx: ctx, cancel: cancel}
	m.send = func(tea.Msg) {}
	if cfg.Free != nil {
		m.free = cfg.Free()
	}
	return m
}

// Init starts the scan and the spinner.
func (m *Model) Init() tea.Cmd {
	return tea.Batch(tick(), func() tea.Msg {
		p := m.cfg.Scan(m.ctx, func(name string, i, n int) { m.send(scanRuleMsg{name, i, n}) })
		return scanDoneMsg{p}
	})
}

func tick() tea.Cmd {
	return tea.Tick(90*time.Millisecond, func(time.Time) tea.Msg { return tickMsg{} })
}

// Update handles one event.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case tickMsg:
		m.spin++
		if m.phase == scanning {
			return m, tick()
		}
	case scanRuleMsg:
		m.scanRule, m.scanDone, m.scanN = msg.name, msg.i, msg.n
	case scanDoneMsg:
		return m.scanned(msg.plan)
	case tea.KeyPressMsg:
		return m.key(msg.String())
	}
	return m, nil
}

func (m *Model) finish() (tea.Model, tea.Cmd) {
	m.phase = finished
	return m, tea.Quit
}

func (m *Model) scanned(p *plan.Plan) (tea.Model, tea.Cmd) {
	m.result.Plan = p
	if m.ctx.Err() != nil {
		return m.finish()
	}
	for _, verdict := range []string{plan.Trim, plan.Ask} {
		// Commands in file order, then each rule's folders together, the biggest rule first and
		// the biggest folder first within it.
		var commands []plan.Item
		var rules [][]plan.Item
		index := map[string]int{}
		for _, it := range p.Items {
			switch {
			case it.Verdict != verdict:
			case len(it.Run) > 0:
				commands = append(commands, it)
			default:
				i, ok := index[it.Rule]
				if !ok {
					i = len(rules)
					index[it.Rule] = i
					rules = append(rules, nil)
				}
				rules[i] = append(rules[i], it)
			}
		}
		for _, r := range rules {
			slices.SortStableFunc(r, func(a, b plan.Item) int { return cmp.Compare(b.Size, a.Size) })
		}
		slices.SortStableFunc(rules, func(a, b []plan.Item) int { return cmp.Compare(total(b), total(a)) })

		add := func(it plan.Item) {
			m.entries = append(m.entries, entry{it, verdict == plan.Trim})
		}
		for _, it := range commands {
			m.lines = append(m.lines, line{from: len(m.entries), to: len(m.entries) + 1})
			add(it)
		}
		for _, r := range rules {
			if len(r) > 1 {
				m.lines = append(m.lines, line{from: len(m.entries), to: len(m.entries) + len(r), group: true})
			}
			for _, it := range r {
				m.lines = append(m.lines, line{from: len(m.entries), to: len(m.entries) + 1, child: len(r) > 1})
				add(it)
			}
		}
	}
	if len(m.entries) == 0 {
		return m.finish()
	}
	m.phase = choosing
	return m, nil
}

func (m *Model) key(k string) (tea.Model, tea.Cmd) {
	switch m.phase {
	case scanning:
		if k == "q" || k == "esc" || k == "ctrl+c" {
			m.cancel()
			return m.finish()
		}
	case confirming:
		switch k {
		case "y", "Y":
			m.result.Chosen = m.chosen()
			return m.finish()
		case "ctrl+c":
			return m.finish()
		}
		m.phase = choosing // anything else is the default answer: no
	case choosing:
		switch k {
		case "q", "esc", "ctrl+c":
			return m.finish()
		case "up", "k":
			m.cursor = max(m.cursor-1, 0)
		case "down", "j":
			m.cursor = min(m.cursor+1, len(m.lines)-1)
		case "space", "x":
			l := m.lines[m.cursor]
			tick := m.ticked(l) != l.to-l.from // a group that's only partly ticked becomes all ticked
			for i := l.from; i < l.to; i++ {
				m.entries[i].checked = tick
			}
		case "a":
			m.toggleAll()
		case "enter":
			if n, _ := m.totals(); n > 0 {
				m.phase = confirming
			}
		}
	}
	return m, nil
}

// ticked counts the line's items that are ticked.
func (m *Model) ticked(l line) int {
	n := 0
	for i := l.from; i < l.to; i++ {
		if m.entries[i].checked {
			n++
		}
	}
	return n
}

func total(items []plan.Item) int64 {
	var size int64
	for _, it := range items {
		size += it.Size
	}
	return size
}

func (m *Model) items(l line) []plan.Item {
	var out []plan.Item
	for i := l.from; i < l.to; i++ {
		out = append(out, m.entries[i].item)
	}
	return out
}

func (m *Model) toggleAll() {
	all := true
	for _, e := range m.entries {
		all = all && e.checked
	}
	for i := range m.entries {
		m.entries[i].checked = !all
	}
}

func (m *Model) totals() (int, int64) {
	n, size := 0, int64(0)
	for _, e := range m.entries {
		if e.checked {
			n++
			size += e.item.Size
		}
	}
	return n, size
}

func (m *Model) chosen() []plan.Item {
	var out []plan.Item
	for _, e := range m.entries {
		if e.checked {
			out = append(out, e.item)
		}
	}
	return out
}

// View draws the current phase. It's empty at the end, so the list doesn't stay on screen above
// the results.
func (m *Model) View() tea.View { return tea.NewView(m.view()) }

func (m *Model) view() string {
	switch m.phase {
	case scanning:
		line := m.spinFrame() + " Scanning"
		if m.scanRule != "" {
			line += m.t.Dim.Render(fmt.Sprintf(" %s (%d/%d)", m.scanRule, m.scanDone+1, m.scanN))
		}
		return line
	case finished:
		return ""
	}
	return m.viewList()
}

func (m *Model) spinFrame() string {
	frames := []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
	return m.t.Accent.Render(frames[m.spin%len(frames)])
}

func (m *Model) w() int {
	if m.width > 0 {
		return m.width
	}
	return 80
}

func (m *Model) h() int {
	if m.height > 0 {
		return m.height
	}
	return 24
}

const (
	maxName   = 30
	sizeWidth = 7
	ageWidth  = 9  // the width of its heading, UNCHANGED
	maxRows   = 15 // the most rows shown at once, however tall the window

	childIndent = 4 // how far a group's folders sit in from the group's line
)

func (m *Model) viewList() string {
	ruleW, nameW := len("RULE"), 0 // the rule column is never narrower than its heading
	for _, e := range m.entries {
		ruleW = max(ruleW, lipgloss.Width(e.item.Rule))
	}
	for _, l := range m.lines {
		w := lipgloss.Width(m.name(l))
		if l.child { // a group's folder starts under the rule name, so it has that room too
			w -= ruleW + 2 - childIndent
		}
		nameW = max(nameW, w)
	}
	nameW = min(nameW, maxName)
	showAge := m.w() >= 50
	used := 2 + 4 + ruleW + 2 + 2 + sizeWidth
	if showAge {
		used += 2 + ageWidth
	}
	nameW = max(min(nameW, m.w()-used-1), 0)

	var lines []string
	cursorLine, section := 0, ""
	for i, l := range m.lines {
		if v := m.entries[l.from].item.Verdict; v != section {
			if section != "" {
				lines = append(lines, "")
			}
			section = v
			lines = append(lines, m.heading(section))
		}
		if i == m.cursor {
			cursorLine = len(lines)
		}
		lines = append(lines, m.row(i, ruleW, nameW, showAge))
	}

	detail := m.detailBlock()
	room := m.h() - 6 - len(detail) - 1
	if room < 3 { // too short a window to say more than the rows
		detail, room = nil, m.h()-6
	}

	n := len(lines)
	page := min(max(room, 3), maxRows)
	if n > page {
		start := min(max(cursorLine-page/2, 0), n-page)
		lines = lines[start : start+page]
	}

	head := m.t.Strong.Render("Select what to clean")
	if m.free > 0 {
		head += m.t.Dim.Render("  (" + output.HumanSize(m.free) + " free)")
	}
	parts := append([]string{head, "", m.columnHeadings(ruleW, nameW, showAge)}, lines...)
	if detail != nil {
		parts = append(append(parts, ""), detail...)
	}
	return strings.Join(append(parts, "", m.footer(n > page)), "\n")
}

// detailBlock says what the highlighted row would do. Its height is the tallest any row needs,
// so the list doesn't jump as the cursor moves.
func (m *Model) detailBlock() []string {
	height := 0
	for _, l := range m.lines {
		height = max(height, len(m.detail(l)))
	}
	block := m.detail(m.lines[m.cursor])
	for i := range block {
		block[i] = m.t.Dim.Render(block[i])
	}
	for len(block) < height {
		block = append(block, "")
	}
	return block
}

func (m *Model) detail(l line) []string {
	it := m.entries[l.from].item
	what := []string{m.tilde(it.Path)}
	switch {
	case l.group:
		what[0] = fmt.Sprintf("%d folders", l.to-l.from)
		if it.Prefix != "" {
			what[0] += " in " + m.tilde(it.Prefix)
		}
	case len(it.Run) > 0:
		what[0] = strings.Join(it.Run, " ")
	}
	if it.Cost != "" {
		what = append(what, "Costs: "+it.Cost)
	}
	var lines []string
	wrap := lipgloss.NewStyle().Width(m.w())
	for _, text := range what {
		for _, line := range strings.Split(wrap.Render(text), "\n") {
			lines = append(lines, strings.TrimRight(line, " "))
		}
	}
	return lines
}

// tilde shortens the home folder to ~.
func (m *Model) tilde(path string) string {
	if rest, ok := strings.CutPrefix(path, m.cfg.Home+"/"); ok && m.cfg.Home != "" {
		return "~/" + rest
	}
	return path
}

// columnHeadings names the columns. It sits above the list, so it stays when the list scrolls.
func (m *Model) columnHeadings(ruleW, nameW int, showAge bool) string {
	line := "      " + output.Pad("RULE", ruleW) + "  " + output.Pad(output.Clip("WHAT", nameW), nameW) + "  " + output.PadLeft("SIZE", sizeWidth)
	if showAge {
		line += "  UNCHANGED"
	}
	return m.t.Dim.Render(line)
}

func (m *Model) heading(verdict string) string {
	if verdict == plan.Ask {
		return m.t.Ask.Render("Ask")
	}
	return m.t.Accent.Render("Trim")
}

// name is what the WHAT column shows: a folder's name, a command, or how many folders a
// group holds.
func (m *Model) name(l line) string {
	it := m.entries[l.from].item
	switch {
	case l.group:
		return fmt.Sprintf("%d folders", l.to-l.from)
	}
	return output.DisplayPath(it)
}

func (m *Model) row(i, ruleW, nameW int, showAge bool) string {
	l := m.lines[i]
	items := m.items(l)
	focused := i == m.cursor
	pointer, box := "  ", "[ ]"
	if focused {
		pointer = m.t.Accent.Render("> ")
	}
	switch m.ticked(l) {
	case 0:
	case len(items):
		box = m.t.Accent.Render("[x]")
	default:
		box = m.t.Accent.Render("[-]")
	}
	var text string
	if l.child {
		// A group's folder sits in under its group's line and takes the rule name's room.
		w := ruleW + 2 + nameW - childIndent
		name := output.Pad(output.Clip(m.name(l), w), w)
		if focused {
			name = m.t.Accent.Render(name)
		}
		text = strings.Repeat(" ", childIndent) + box + " " + name
	} else {
		rule := output.Pad(items[0].Rule, ruleW)
		if focused {
			rule = m.t.Accent.Render(rule)
		}
		text = box + " " + rule + "  " + m.t.Dim.Render(output.Pad(output.Clip(m.name(l), nameW), nameW))
	}
	size := ""
	if s := total(items); s > 0 {
		size = output.HumanSize(s)
	}
	line := pointer + text + "  " + output.PadLeft(size, sizeWidth)
	if showAge {
		line += "  " + m.t.Dim.Render(output.PadLeft(m.age(l), ageWidth))
	}
	return strings.TrimRight(line, " ")
}

func (m *Model) age(l line) string {
	it := m.entries[l.from].item
	if l.group || len(it.Run) > 0 || it.Newest.IsZero() {
		return ""
	}
	return output.HumanAge(m.cfg.Now().Sub(it.Newest))
}

func (m *Model) footer(scrolled bool) string {
	if m.phase == confirming {
		n, size := m.totals()
		what := output.Plural(n, "item")
		if size > 0 {
			what += ", " + output.HumanSize(size)
		}
		return "Clean " + what + "? [y/N] "
	}
	help := "↑/↓ move  space select  a all  enter continue  q quit"
	if m.w() < 58 {
		help = "space select  enter continue  q quit"
	}
	if m.w() < 38 {
		help = "enter continue  q quit"
	}
	if scrolled {
		help += fmt.Sprintf("  (%d/%d)", m.cursor+1, len(m.lines))
	}
	return m.t.Dim.Render(help)
}

// Run shows the program and reports how the session ended.
func Run(cfg Config) (Result, error) {
	m := New(cfg)
	p := tea.NewProgram(m)
	m.send = p.Send
	final, err := p.Run()
	if err != nil {
		return Result{}, err
	}
	return final.(*Model).result, nil
}
