// Package procs answers whether a process is running, for unless_running.
package procs

import (
	"fmt"
	"os/exec"
	"strings"
)

// List returns the full command line of every process. An error means the answer is unknown,
// and callers keep what they were about to act on.
func List() ([]string, error) {
	out, err := exec.Command("/bin/ps", "-axww", "-o", "args=").Output()
	if err != nil {
		return nil, fmt.Errorf("listing processes: %w", err)
	}
	return strings.Split(string(out), "\n"), nil
}

// Hold says why a rule must wait while one of words is running, or "" when none is. A listing
// that fails holds it too.
func Hold(words []string, list func() ([]string, error)) string {
	if len(words) == 0 {
		return ""
	}
	lines, err := list()
	if err != nil {
		return "can't tell what's running: " + err.Error()
	}
	if w, ok := Running(lines, words); ok {
		return w + " is running"
	}
	return ""
}

// Running returns the first word found in a process's command line. Searching the whole
// command line finds tools whose process name says nothing (the Gradle daemon is "java", npm
// renames itself "npm install ..."). The word has to stand alone, with no letter, digit or _
// touching it, so xcodebuild doesn't match the long-running xcodebuildmcp and hold a rule
// forever.
func Running(lines, words []string) (string, bool) {
	for _, w := range words {
		for _, l := range lines {
			if containsWord(l, w) {
				return w, true
			}
		}
	}
	return "", false
}

func containsWord(line, word string) bool {
	for from := 0; from <= len(line); {
		i := strings.Index(line[from:], word)
		if i < 0 {
			return false
		}
		start, end := from+i, from+i+len(word)
		if (start == 0 || !isWordByte(line[start-1])) && (end == len(line) || !isWordByte(line[end])) {
			return true
		}
		from = start + 1
	}
	return false
}

func isWordByte(c byte) bool {
	return c == '_' || '0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}
