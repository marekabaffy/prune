// Package remove deletes folders the plan judged removable.
//
// The deleting happens in a child process, because a delete can block in the kernel where even
// SIGKILL can't reach it (seen on Macs up for months). The parent never waits for a child
// without a time limit: a child that won't die is reported and left behind, and it keeps the
// run lock, so the next run can tell.
//
// The child renames a folder aside before deleting it (see removeTree). A deletion that doesn't
// finish leaves that renamed folder, a tombstone, and the result says where it is: no glob
// matches it, so it's left for you to delete.
//
// An interrupted run (Ctrl-C, or launchd stopping the job) stops what's running, reports it and
// skips the rest.
package remove

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/marekabaffy/prune/internal/evidence"
	"github.com/marekabaffy/prune/internal/plan"
	"github.com/marekabaffy/prune/internal/runlog"
)

// Logger records removals. Run stops removing when it can't write.
type Logger interface {
	Write(runlog.Record) error
}

// Results of trying to remove an item.
const (
	Removed = "removed" // gone
	Kept    = "kept"    // the child found it changed, or a check refused it; nothing was removed
	Skipped = "skipped" // not attempted: interrupted, or an earlier removal is stuck
	Stuck   = "stuck"   // the child wouldn't die; it may still finish
	Failed  = "failed"  // the command failed, or the removal didn't finish
	Ran     = "ran"     // a command finished successfully
)

// Exit statuses of the child.
const (
	exitRemoved   = 0
	exitUnchanged = 10 // nothing was removed
	exitLeftover  = 11 // renamed aside, and the deletion didn't finish
)

// Outcome is what happened to one item.
type Outcome struct {
	Item       plan.Item
	Result     string
	Reason     string
	FreeBefore int64
	FreeAfter  int64
	LogFailed  bool // done, but the log didn't record it
}

// Failure reports whether the outcome should make the command exit non-zero.
func (o Outcome) Failure() bool {
	return o.Result == Stuck || o.Result == Failed || o.LogFailed
}

// Options configure a run.
type Options struct {
	Ctx     context.Context // cancelled to interrupt the run; never by default
	Limit   time.Duration   // for each removal or command; 5 minutes by default
	Home    string          // where commands run, and whose volume they're measured on
	Recheck func(plan.Item) string
	Log     Logger
	Lock    *os.File // inherited by each child

	OnStart func(plan.Item) // called as an item begins
	OnDone  func(Outcome)   // called as an item ends

	// Replaceable in tests.
	FreeOn    func(string) (int64, error)
	Command   func(args []string) *exec.Cmd
	Kill      func(*os.Process) error
	KillGrace time.Duration
}

func (o Options) withDefaults() Options {
	if o.Ctx == nil {
		o.Ctx = context.Background()
	}
	if o.Limit == 0 {
		o.Limit = 5 * time.Minute
	}
	if o.Recheck == nil {
		o.Recheck = func(plan.Item) string { return "" }
	}
	if o.FreeOn == nil {
		o.FreeOn = plan.FreeSpace
	}
	if o.Command == nil {
		o.Command = selfCommand
	}
	if o.Kill == nil {
		// Children run in their own process group, so this also ends anything they started.
		o.Kill = func(p *os.Process) error { return syscall.Kill(-p.Pid, syscall.SIGKILL) }
	}
	if o.Home == "" {
		o.Home = "/"
	}
	if o.KillGrace == 0 {
		o.KillGrace = 5 * time.Second
	}
	return o
}

// selfCommand runs this program again, as the removal child.
func selfCommand(args []string) *exec.Cmd {
	exe, err := os.Executable()
	if err != nil {
		exe = os.Args[0]
	}
	return exec.Command(exe, args...)
}

// Order is the order items are acted on: commands first, in file order, then folders.
func Order(items []plan.Item) []plan.Item {
	items = slices.Clone(items)
	slices.SortStableFunc(items, func(a, b plan.Item) int {
		switch ca, cb := len(a.Run) > 0, len(b.Run) > 0; {
		case ca && !cb:
			return -1
		case cb && !ca:
			return 1
		}
		return 0
	})
	return items
}

// Run acts on items and reports each one.
func Run(items []plan.Item, opts Options) []Outcome {
	opts = opts.withDefaults()
	items = Order(items)

	logBroken, stuck := false, false
	out := make([]Outcome, 0, len(items))
	for _, it := range items {
		o := Outcome{Item: it}
		if opts.OnStart != nil {
			opts.OnStart(it)
		}
		dir := opts.Home
		if it.Path != "" {
			dir = filepath.Dir(it.Path)
		}
		var before int64
		if opts.Ctx.Err() == nil && !stuck && !logBroken { // don't wait on a volume for what's skipped
			before, _ = probeFree(opts.FreeOn, dir)
			o.FreeBefore = before
		}
		switch {
		case logBroken:
			o.Result, o.Reason = Failed, "the log can't be written, so removing nothing more"
		case opts.Ctx.Err() != nil:
			o.Result, o.Reason = Skipped, "interrupted"
		case stuck:
			// The disk isn't answering: the next removal would most likely hang as well.
			o.Result, o.Reason = Skipped, "an earlier removal is stuck; the next run after a restart takes it"
		default:
			if reason := opts.Recheck(it); reason != "" {
				o.Result, o.Reason = Kept, reason
				break
			}
			if opts.Ctx.Err() != nil { // the check can take a while; don't start anything after it
				o.Result, o.Reason = Skipped, "interrupted"
				break
			}
			if err := opts.Log.Write(runlog.Record{Event: "start", Rule: it.Rule, Path: it.Path, Run: it.Run, Size: it.Size, FreeBefore: before}); err != nil {
				logBroken = true
				o.Result, o.Reason = Failed, "can't write the log: "+err.Error()
				break
			}
			if len(it.Run) > 0 {
				o.Result, o.Reason = runCommand(it, opts.Limit, opts)
			} else {
				o.Result, o.Reason = spawn(it, opts.Limit, opts)
			}
			stuck = o.Result == Stuck && len(it.Run) == 0 // a stuck command says nothing of the disk
			o.FreeAfter, _ = probeFree(opts.FreeOn, dir)
			if err := opts.Log.Write(runlog.Record{Event: o.Result, Rule: it.Rule, Path: it.Path, Run: it.Run, Size: it.Size, Reason: o.Reason, FreeBefore: before, FreeAfter: o.FreeAfter}); err != nil {
				logBroken, o.LogFailed = true, true
			}
		}
		out = append(out, o)
		if opts.OnDone != nil {
			opts.OnDone(o)
		}
	}
	return out
}

// spawn runs one removal child and classifies how it ended.
func spawn(it plan.Item, limit time.Duration, opts Options) (string, string) {
	cmd := opts.Command(childArgs(it, limit))
	if opts.Lock != nil {
		// The child holds the run lock too, so one that outlives this run still blocks the next.
		cmd.ExtraFiles = []*os.File{opts.Lock}
	}
	res := supervise(cmd, limit, opts)
	switch {
	case res.startErr != nil:
		return Failed, res.startErr.Error()
	case res.stuck:
		return Stuck, "still running after a kill; it's blocked in the kernel, and a restart clears it; after the restart, " + unfinished(it)
	case res.interrupted:
		return Failed, "interrupted; " + unfinished(it)
	case res.timedOut:
		return Failed, "ran out of time; " + unfinished(it)
	case res.signal != "":
		return Failed, "the removal process was ended by " + res.signal + "; " + unfinished(it)
	case res.code == exitUnchanged:
		return Kept, res.output
	case res.code == exitLeftover:
		return Failed, res.output
	case res.code != exitRemoved:
		return Failed, fmt.Sprintf("the removal process exited with status %d: %s; %s", res.code, res.output, unfinished(it))
	}
	return Removed, ""
}

// unfinished says where a removal cut short leaves what it didn't delete. The child may have
// stopped before the rename, and the disk may not be answering, so it isn't looked up.
func unfinished(it plan.Item) string {
	return "if it got as far as renaming the folder, what's left is at " + filepath.Join(filepath.Dir(it.Path), Tombstone(it.Self)) + "; delete it by hand"
}

// freeProbeLimit bounds a free-space reading, so a volume that stops answering can't hang the run.
var freeProbeLimit = 10 * time.Second

func probeFree(f func(string) (int64, error), dir string) (int64, error) {
	type answer struct {
		n   int64
		err error
	}
	ch := make(chan answer, 1)
	go func() {
		n, err := f(dir)
		ch <- answer{n, err}
	}()
	select {
	case a := <-ch:
		return a.n, a.err
	case <-time.After(freeProbeLimit):
		return 0, errors.New("the volume didn't answer")
	}
}

// runCommand runs a command rule from the home folder and classifies how it ended. The command
// doesn't get the run lock: a tool may start a background helper that would keep it forever.
func runCommand(it plan.Item, limit time.Duration, opts Options) (string, string) {
	cmd := exec.Command(it.Run[0], it.Run[1:]...)
	cmd.Dir = opts.Home
	res := supervise(cmd, limit, opts)
	switch {
	case res.startErr != nil:
		return Failed, res.startErr.Error()
	case res.stuck:
		return Stuck, "still running after a kill; it's blocked in the kernel, and a restart clears it"
	case res.interrupted:
		return Failed, "interrupted and stopped"
	case res.timedOut:
		return Failed, "ran out of time and was stopped"
	case res.signal != "":
		return Failed, "ended by " + res.signal
	case res.code != 0:
		return Failed, fmt.Sprintf("exited with status %d: %s", res.code, lastLine(res.output))
	}
	return Ran, ""
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return lines[len(lines)-1]
}

type supervised struct {
	startErr    error
	stuck       bool
	timedOut    bool
	interrupted bool
	code        int
	signal      string // set when a signal ended it, as in "signal: killed"
	output      string
}

// supervise runs cmd until it ends, its time limit passes or the run is interrupted, and never
// waits for it past that plus a grace period. Output goes to a file, not a pipe: a stuck child holding a pipe would block the read.
func supervise(cmd *exec.Cmd, limit time.Duration, opts Options) supervised {
	output, err := os.CreateTemp("", "prune-output-*")
	if err != nil {
		return supervised{startErr: err}
	}
	defer os.Remove(output.Name())
	defer output.Close()
	cmd.Stdout, cmd.Stderr = output, output
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return supervised{startErr: err}
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	var res supervised
	var waitErr error
	select {
	case waitErr = <-done:
	case <-time.After(limit):
		res.timedOut = true
	case <-opts.Ctx.Done():
		res.interrupted = true
	}
	if res.timedOut || res.interrupted {
		select {
		case waitErr = <-done: // it finished just now; its process ID is no longer ours to signal
		default:
			_ = opts.Kill(cmd.Process)
			select {
			case waitErr = <-done:
			case <-time.After(opts.KillGrace):
				res.stuck = true
				return res
			}
		}
	}
	res.output = strings.TrimSpace(tail(output.Name()))
	if waitErr != nil {
		var ee *exec.ExitError
		if !errors.As(waitErr, &ee) {
			res.startErr = waitErr
			return res
		}
		res.code = ee.ExitCode()
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			res.signal = ee.String()
		}
	}
	return res
}

// outputTail is how much of a command's output is kept for the report.
const outputTail = 8 * 1024

// tail returns the end of a file. Only the end explains a failure, and a chatty tool shouldn't
// be read into memory whole.
func tail(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return ""
	}
	offset := max(fi.Size()-outputTail, 0)
	buf := make([]byte, fi.Size()-offset)
	n, err := f.ReadAt(buf, offset)
	if err != nil && n == 0 {
		return ""
	}
	return string(buf[:n])
}

func childArgs(it plan.Item, limit time.Duration) []string {
	return []string{
		"__remove",
		filepath.Dir(it.Path), filepath.Base(it.Path),
		strconv.FormatInt(it.Self.Dev, 10), strconv.FormatUint(it.Self.Ino, 10),
		strconv.FormatInt(it.Parent.Dev, 10), strconv.FormatUint(it.Parent.Ino, 10),
		strconv.FormatInt(it.Cutoff.UnixNano(), 10),
		strconv.FormatInt(limit.Milliseconds(), 10),
	}
}

// Child is the removal process: prune __remove <parent> <name> <dev> <ino> <parent dev>
// <parent ino> <cutoff ns> <limit ms>. It reports through its exit status and stdout.
//
// See removeTree for what it checks.
func Child(args []string) int {
	if len(args) != 8 {
		fmt.Println("bad arguments")
		return exitUnchanged
	}
	parent, name := args[0], args[1]
	nums := make([]int64, 6)
	for i, a := range args[2:] {
		n, err := strconv.ParseInt(a, 10, 64)
		if err != nil {
			fmt.Println("bad arguments")
			return exitUnchanged
		}
		nums[i] = n
	}
	self := evidence.Identity{Dev: nums[0], Ino: uint64(nums[1])}
	want := evidence.Identity{Dev: nums[2], Ino: uint64(nums[3])}
	cutoff := time.Unix(0, nums[4])
	limit := time.Duration(nums[5]) * time.Millisecond

	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	code, msg := removeTree(ctx, parent, name, self, want, cutoff)
	if msg != "" {
		fmt.Println(msg)
	}
	return code
}
