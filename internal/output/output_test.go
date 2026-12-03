package output

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/marekabaffy/prune/internal/plan"
	"github.com/marekabaffy/prune/internal/remove"
)

func TestHumanSizeIsDecimal(t *testing.T) {
	for n, want := range map[int64]string{999: "999 B", 1500: "2 KB", 500e6: "500 MB", 1_500_000_000: "1.5 GB", 2e12: "2.0 TB"} {
		if got := HumanSize(n); got != want {
			t.Errorf("%d = %q, want %q", n, got, want)
		}
	}
}

func TestTable(t *testing.T) {
	now := time.Now()
	p := &plan.Plan{
		Items: []plan.Item{
			{Rule: "dd", Path: "/h/dd/proj-a", Prefix: "/h/dd", Verdict: plan.Trim, Size: 2e9, Newest: now.Add(-9 * 24 * time.Hour)},
			{Rule: "emu", Path: "/h/emu/p.avd", Prefix: "/h/emu", Verdict: plan.Ask, Size: 15e9, Newest: now.Add(-61 * 24 * time.Hour), Cost: "data"},
			{Rule: "docker", Run: []string{"docker", "prune"}, Verdict: plan.Trim},
			{Rule: "dd", Path: "/h/dd/proj-b", Prefix: "/h/dd", Verdict: plan.Keep, Reason: "changed within 7d"},
			{Rule: "dd", Path: "/h/dd/proj-c", Prefix: "/h/dd", Verdict: plan.Keep, Reason: "changed within 7d"},
			{Rule: "x", Path: "/h/x/y", Prefix: "/h/x", Verdict: plan.Keep, Reason: "contains a mount point: /h/x/y/z"},
		},
		Notes: []string{"dd: couldn't read 1 folder(s)"},
	}
	var b bytes.Buffer
	if err := Table(&b, p, now); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{"proj-a", "9 days", "61 days", "data", "docker prune", "RULE", "FOLDER", "SIZE", "UNCHANGED",
		"proj-b", "changed within 7d", "contains a mount point: /h/x/y/z", "note: dd:"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	// Trim first, then Ask, then Keep, each in plan order.
	var order []string
	for _, line := range strings.Split(out, "\n")[1:] {
		if f := strings.Fields(line); len(f) > 1 && f[0] != "note:" {
			order = append(order, f[0]+" "+f[1])
		}
	}
	if got := strings.Join(order, ","); got != "trim dd,trim docker,ask emu,keep dd,keep dd,keep x" {
		t.Errorf("order = %s\n%s", got, out)
	}
}

func TestResultsSummary(t *testing.T) {
	var b bytes.Buffer
	outcomes := []remove.Outcome{
		{Item: plan.Item{Rule: "d", Path: "/h/d/a", Prefix: "/h/d", Size: 3e9}, Result: remove.Removed},
		{Item: plan.Item{Rule: "c", Run: []string{"tool"}}, Result: remove.Ran},
		{Item: plan.Item{Rule: "d", Path: "/h/d/b", Prefix: "/h/d", Size: 1e9}, Result: remove.Failed, Reason: "operation not permitted"},
	}
	if err := Results(&b, outcomes, 100e9, 103e9, false); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"1 problem", "Removed 1 folder (3.0 GB)", "ran 1 command", "operation not permitted", "100.0 GB → 103.0 GB"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing %q in:\n%s", want, b.String())
		}
	}
}

func TestClip(t *testing.T) {
	if got := Clip("abcdef", 4); got != "abc…" {
		t.Errorf("%q", got)
	}
}

func TestEmptyPlan(t *testing.T) {
	var b bytes.Buffer
	Table(&b, &plan.Plan{}, time.Now())
	if !strings.Contains(b.String(), "No rule found anything") {
		t.Errorf("%q", b.String())
	}
}
