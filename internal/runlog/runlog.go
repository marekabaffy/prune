// Package runlog keeps the record of everything prune removed: one JSON object per line, in a
// file per month under ~/Library/Logs/prune. A start record is written before each removal, so
// a run that dies partway still says what it was doing.
package runlog

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

const schemaVersion = 1

// Record is one line of the log.
type Record struct {
	V          int       `json:"v"`
	Time       time.Time `json:"time"`
	Event      string    `json:"event"` // start, or a removal's result
	Rule       string    `json:"rule"`
	Path       string    `json:"path,omitempty"`
	Run        []string  `json:"run,omitempty"`
	Size       int64     `json:"size,omitempty"`
	Reason     string    `json:"reason,omitempty"`
	FreeBefore int64     `json:"free_before,omitempty"`
	FreeAfter  int64     `json:"free_after,omitempty"`
}

// Log is an open log file.
type Log struct {
	f   *os.File
	now func() time.Time
}

// Open opens this month's file in dir for appending.
func Open(dir string, now func() time.Time) (*Log, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	name := now().Format("2006-01") + ".jsonl"
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	return &Log{f: f, now: now}, nil
}

// Write appends one record.
func (l *Log) Write(r Record) error {
	r.V, r.Time = schemaVersion, l.now()
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = l.f.Write(append(b, '\n'))
	return err
}

// Close closes the file.
func (l *Log) Close() error { return l.f.Close() }

// Read returns every record in dir, oldest first. A line that doesn't parse (a run killed
// mid-write) is skipped.
func Read(dir string) ([]Record, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	var out []Record
	for _, name := range files {
		f, err := os.Open(name)
		if err != nil {
			return nil, fmt.Errorf("reading the log: %w", err)
		}
		scan := bufio.NewScanner(f)
		scan.Buffer(make([]byte, 0, 64*1024), 1<<20)
		for scan.Scan() {
			var r Record
			if json.Unmarshal(scan.Bytes(), &r) == nil {
				out = append(out, r)
			}
		}
		f.Close()
		if err := scan.Err(); err != nil {
			return nil, fmt.Errorf("reading the log: %w", err)
		}
	}
	return out, nil
}
