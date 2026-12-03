// Package plan turns a config into a list of items, each with a verdict and the reason for it.
// It writes nothing and runs no rule's command.
package plan

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/marekabaffy/prune/internal/config"
	"github.com/marekabaffy/prune/internal/evidence"
	"github.com/marekabaffy/prune/internal/guard"
	"github.com/marekabaffy/prune/internal/match"
	"github.com/marekabaffy/prune/internal/procs"
)

// Verdicts an item can end with.
const (
	Trim = "trim"
	Ask  = "ask"
	Keep = "keep"
)

// Item is one thing a rule found: a folder, or a command to run.
type Item struct {
	Rule    string    `json:"rule"`
	Path    string    `json:"path,omitempty"`
	Prefix  string    `json:"-"` // the rule's literal path prefix, for shorter display
	Run     []string  `json:"run,omitempty"`
	Verdict string    `json:"verdict"`
	Reason  string    `json:"reason,omitempty"`
	Newest  time.Time `json:"newest,omitzero"`
	Size    int64     `json:"size,omitempty"` // allocated bytes; known only for fully read folders
	Cost    string    `json:"cost,omitempty"`

	// What a removal needs to confirm it's acting on what was judged.
	Self   evidence.Identity `json:"-"`
	Parent evidence.Identity `json:"-"`
	Cutoff time.Time         `json:"-"`
}

// Options are the plan's inputs from the outside world, replaceable in tests.
type Options struct {
	Now        time.Time
	Home       string
	ScanBudget time.Duration // how long one folder may take to read; past it, the folder is kept
	Workers    int
	Procs      func() ([]string, error)
	LookPath   func(string) (string, error)
	FreeOn     func(string) (int64, error)         // free space on the volume holding a path
	OnRule     func(name string, index, total int) // called before each rule is judged
}

// Defaults fills in what a real run uses.
func (o Options) withDefaults() Options {
	if o.Now.IsZero() {
		o.Now = time.Now()
	}
	if o.ScanBudget == 0 {
		o.ScanBudget = 2 * time.Minute
	}
	if o.Workers == 0 {
		o.Workers = 4
	}
	if o.Procs == nil {
		o.Procs = procs.List
	}
	if o.LookPath == nil {
		o.LookPath = exec.LookPath
	}
	if o.FreeOn == nil {
		o.FreeOn = FreeSpace
	}
	return o
}

// Plan is the result of a scan.
type Plan struct {
	Items []Item
	Notes []string
}

// Build judges every rule of cfg, in file order.
func Build(ctx context.Context, cfg *config.Config, opts Options) *Plan {
	opts = opts.withDefaults()
	g := guard.New(opts.Home, cfg.Protect)
	p := &Plan{}

	for i, r := range cfg.Rules {
		if opts.OnRule != nil {
			opts.OnRule(r.Name, i, len(cfg.Rules))
		}
		hold := procs.Hold(r.UnlessRunning, opts.Procs)
		if hold == "" && r.Below > 0 {
			hold = plentyFree(r, opts)
		}
		if r.IsCommand() {
			p.Items = append(p.Items, commandItem(r, hold, opts))
			continue
		}
		items, notes := folderItems(ctx, r, hold, g, opts)
		p.Items = append(p.Items, items...)
		p.Notes = append(p.Notes, notes...)
	}
	resolveOverlaps(p.Items)
	return p
}

// plentyFree holds a rule back while the disk has at least its below in free space. A disk
// that can't be measured holds it back too.
func plentyFree(r config.Rule, opts Options) string {
	where := opts.Home
	if !r.IsCommand() {
		where = guard.LiteralPrefix(r.Path)
	}
	free, err := opts.FreeOn(where)
	switch {
	case err != nil:
		return "can't measure free space: " + err.Error()
	case free >= r.Below:
		return "more than " + strconv.FormatFloat(float64(r.Below)/1e9, 'f', -1, 64) + " GB free"
	}
	return ""
}

// FreeSpace is what df shows as available on the volume holding path.
func FreeSpace(path string) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, err
	}
	return int64(st.Bavail) * int64(st.Bsize), nil
}

func commandItem(r config.Rule, hold string, opts Options) Item {
	it := Item{Rule: r.Name, Run: r.Run, Verdict: string(r.Verdict), Cost: r.Cost}
	if hold != "" {
		it.Verdict, it.Reason = Keep, hold
		return it
	}
	if _, err := opts.LookPath(r.Run[0]); err != nil {
		it.Verdict, it.Reason = Keep, r.Run[0]+" isn't installed"
	}
	return it
}

// scanned is one matched folder with what the scan found.
type scanned struct {
	item Item
	res  evidence.Result
	scan bool // false when it was kept without being read
}

func folderItems(ctx context.Context, r config.Rule, hold string, g *guard.Guard, opts Options) ([]Item, []string) {
	found := match.Expand(r.Path, r.Skip)
	var notes []string
	if n := len(found.Unreadable); n > 0 {
		notes = append(notes, fmt.Sprintf("%s: couldn't read %d folder(s) while matching, first %s", r.Name, n, found.Unreadable[0]))
	}
	prefix := guard.LiteralPrefix(r.Path)
	cutoff := opts.Now.Add(-r.Age)

	var all []*scanned
	for _, path := range found.Matches {
		if match.Skipped(path, r.Skip) {
			continue
		}
		it := Item{Rule: r.Name, Path: path, Prefix: prefix, Verdict: Keep, Cost: r.Cost, Cutoff: cutoff}
		s := &scanned{item: it}
		switch reason := g.Refuse(path); {
		case reason != "":
			s.item.Reason = reason
		case hold != "":
			s.item.Reason = hold
		default:
			s.scan = true
		}
		all = append(all, s)
	}

	var wg sync.WaitGroup
	slots := make(chan struct{}, opts.Workers)
	for _, s := range all {
		if !s.scan {
			continue
		}
		wg.Add(1)
		slots <- struct{}{}
		go func(s *scanned) {
			defer wg.Done()
			defer func() { <-slots }()
			if ctx.Err() != nil {
				s.res = evidence.Result{Err: evidence.ErrTimeout}
				return
			}
			s.res = scanWithin(ctx, s.item.Path, cutoff, opts.ScanBudget)
		}(s)
	}
	wg.Wait()

	for _, s := range all {
		if s.scan {
			judge(s, r)
		}
	}
	applyKeep(all, r)

	items := make([]Item, 0, len(all))
	for _, s := range all {
		items = append(items, s.item)
	}
	return items, notes
}

// scanWithin bounds a scan even if the disk stops answering: the walk checks the deadline
// itself, and a walk stuck in a system call is left behind.
func scanWithin(ctx context.Context, path string, cutoff time.Time, budget time.Duration) evidence.Result {
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	done := make(chan evidence.Result, 1)
	go func() { done <- evidence.Scan(ctx, path, cutoff) }()
	select {
	case res := <-done:
		return res
	case <-ctx.Done():
		select {
		case res := <-done:
			return res
		case <-time.After(5 * time.Second):
			return evidence.Result{Err: evidence.ErrTimeout}
		}
	}
}

// judge sets the verdict from the scan. Anything short of a complete read keeps the folder.
func judge(s *scanned, r config.Rule) {
	res := s.res
	s.item.Newest, s.item.Self, s.item.Parent = res.Newest, res.Self, res.Parent
	switch {
	case res.Err != nil:
		s.item.Reason = "couldn't read it: " + res.Err.Error()
	case res.Mount != "":
		s.item.Reason = "contains a mount point: " + res.Mount
	case res.ReadOnly != "":
		s.item.Reason = "has a read-only folder inside: " + res.ReadOnly
	case res.Locked != "":
		s.item.Reason = "has something inside that can't be deleted: " + res.Locked
	case res.Recent:
		s.item.Reason = "changed within " + humanDuration(r.Age)
	default:
		s.item.Size = res.Size
		if r.MinSize > 0 && res.Size < r.MinSize {
			s.item.Reason = "smaller than min_size"
			return
		}
		s.item.Verdict = string(r.Verdict)
	}
}

// applyKeep keeps the rule's N newest matches. Folders whose age isn't known exactly (changed
// recently, or not fully read) count as newest: a guess that can only keep more.
func applyKeep(all []*scanned, r config.Rule) {
	if r.Keep == 0 {
		return
	}
	ranked := append([]*scanned{}, all...)
	sort.SliceStable(ranked, func(i, j int) bool {
		a, b := ranked[i], ranked[j]
		if ca, cb := a.res.Complete, b.res.Complete; ca != cb {
			return !ca
		}
		return a.res.Newest.After(b.res.Newest)
	})
	for i, s := range ranked {
		if i >= r.Keep {
			break
		}
		if s.item.Verdict != Keep {
			s.item.Verdict = Keep
			s.item.Reason = fmt.Sprintf("one of the %d newest", r.Keep)
		}
	}
}

// resolveOverlaps settles rules that reach the same folders. The first rule to match a folder
// decides it. A trim folder holding another rule's ask or kept folder is kept, because
// removing it would take that folder too; the reverse is fine, since removing something inside
// a folder that stays harms nothing.
func resolveOverlaps(items []Item) {
	first := map[string]int{}
	for i := range items {
		if items[i].Path == "" {
			continue
		}
		key := strings.ToLower(items[i].Path)
		if j, seen := first[key]; seen {
			items[i].Verdict = Keep
			items[i].Reason = "also matched by [" + items[j].Rule + "], which decides it"
			continue
		}
		first[key] = i
	}
	for child := range items {
		key := strings.ToLower(items[child].Path)
		if items[child].Path == "" || first[key] != child || items[child].Verdict == Trim {
			continue
		}
		for dir := filepath.Dir(key); dir != "/" && dir != "."; dir = filepath.Dir(dir) {
			parent, ok := first[dir]
			if !ok || items[parent].Rule == items[child].Rule || items[parent].Verdict != Trim {
				continue
			}
			items[parent].Verdict = Keep
			items[parent].Reason = "contains " + items[child].Path + ", which [" + items[child].Rule + "] doesn't trim"
		}
	}
}

func humanDuration(d time.Duration) string {
	switch {
	case d%(24*time.Hour) == 0:
		return fmt.Sprintf("%dd", d/(24*time.Hour))
	case d%time.Hour == 0:
		return fmt.Sprintf("%dh", d/time.Hour)
	}
	return fmt.Sprintf("%dm", d/time.Minute)
}
