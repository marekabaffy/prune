package runlog

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWrittenRecordsAreReadBackOldestFirstAcrossMonths(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "logs") // Open creates it
	now := time.Date(2026, 10, 31, 23, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	write := func(r Record) {
		t.Helper()
		l, err := Open(dir, clock)
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		if err := l.Write(r); err != nil {
			t.Fatal(err)
		}
	}
	write(Record{Event: "start", Rule: "d", Path: "/h/dd/a", Size: 42, FreeBefore: 100})
	write(Record{Event: "removed", Rule: "d", Path: "/h/dd/a", Size: 42, FreeBefore: 100, FreeAfter: 142})
	now = now.Add(2 * time.Hour) // November: a new file
	write(Record{Event: "ran", Rule: "c", Run: []string{"tool", "prune"}, FreeBefore: 142, FreeAfter: 150})

	files, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if len(files) != 2 || filepath.Base(files[0]) != "2026-10.jsonl" || filepath.Base(files[1]) != "2026-11.jsonl" {
		t.Fatalf("want a file per month, got %v", files)
	}
	recs, err := Read(dir)
	if err != nil || len(recs) != 3 {
		t.Fatalf("%+v, %v", recs, err)
	}
	if recs[0].Event != "start" || recs[1].Event != "removed" || recs[2].Event != "ran" {
		t.Errorf("out of order: %+v", recs)
	}
	if r := recs[1]; r.V != schemaVersion || r.Path != "/h/dd/a" || r.Size != 42 || r.FreeAfter != 142 || !r.Time.Equal(now.Add(-2*time.Hour)) {
		t.Errorf("%+v", r)
	}
	if r := recs[2]; len(r.Run) != 2 || r.Run[1] != "prune" || !r.Time.Equal(now) {
		t.Errorf("%+v", r)
	}
}

// A run killed mid-write leaves half a line; the records around it still count.
func TestReadSkipsALineThatDoesNotParse(t *testing.T) {
	dir := t.TempDir()
	lines := `{"v":1,"event":"start","rule":"d"}` + "\n" + `{"v":1,"event":"remo` + "\n" + `{"v":1,"event":"removed","rule":"d"}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "2026-11.jsonl"), []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "launchd.log"), []byte("not ours\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	recs, err := Read(dir)
	if err != nil || len(recs) != 2 || recs[1].Event != "removed" {
		t.Fatalf("%+v, %v", recs, err)
	}
}

func TestReadWithNoLogYetIsEmpty(t *testing.T) {
	recs, err := Read(filepath.Join(t.TempDir(), "missing"))
	if err != nil || len(recs) != 0 {
		t.Fatalf("%+v, %v", recs, err)
	}
}

func TestOpenFailsWhereItCannotWrite(t *testing.T) {
	file := filepath.Join(t.TempDir(), "a-file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if l, err := Open(filepath.Join(file, "logs"), time.Now); err == nil {
		l.Close()
		t.Fatal("opened a log inside a file")
	}
}
