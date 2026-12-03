package procs

import (
	"strings"
	"testing"
)

func TestRunning(t *testing.T) {
	cases := []struct {
		line, word string
		want       bool
	}{
		{"/usr/bin/xcodebuild -scheme App", "xcodebuild", true},
		{"xcodebuild", "xcodebuild", true},
		{"npm exec xcodebuildmcp@2.7.0 mcp", "xcodebuild", false},
		{"node /x/.bin/xcodebuildmcp mcp", "xcodebuild", false},
		{"/opt/java --add-opens=x org.gradle.launcher.daemon.bootstrap.GradleDaemon 9.8.2", "GradleDaemon", true},
		{"/Applications/Xcode.app/Contents/SharedFrameworks/SWBBuildService", "Xcode.app", true},
		{"/x/qemu-system-aarch64 -avd Pixel", "qemu-system", true},
		{"/usr/bin/my_xcodebuild", "xcodebuild", false},
		{"xcodebuild2", "xcodebuild", false},
		{"cargoxcodebuild xcodebuild", "xcodebuild", true}, // the second occurrence stands alone
		{"", "xcodebuild", false},
	}
	for _, c := range cases {
		if _, got := Running([]string{c.line}, []string{c.word}); got != c.want {
			t.Errorf("Running(%q, %q) = %v", c.line, c.word, got)
		}
	}
}

func TestRunningReturnsTheWord(t *testing.T) {
	w, ok := Running([]string{"a", "/bin/cargo build"}, []string{"rustc", "cargo"})
	if !ok || w != "cargo" {
		t.Errorf("%q %v", w, ok)
	}
}

func TestListSeesThisTest(t *testing.T) {
	lines, err := List()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(lines, "\n"), ".test") {
		t.Errorf("ps output doesn't include this test binary: %d lines", len(lines))
	}
}
