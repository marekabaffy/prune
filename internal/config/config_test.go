package config

import (
	"errors"
	"strings"
	"testing"
	"time"
)

var testEnv = Env{Home: "/Users/test", TempDir: "/var/folders/ab/T"}

func TestParseValid(t *testing.T) {
	cfg, err := Parse([]byte(`
protect = ["~/.android/avd/agent_android.avd"]

[derived-data]
path           = "~/Library/Developer/Xcode/DerivedData/*"
skip           = ["*.noindex", "~/Library/Developer/Xcode/DerivedData/Keep-*"]
trim           = "7d"
keep           = 2
unless_running = ["xcodebuild"]
min_size       = "1.5GB"
cost           = "a cold build"

[docker]
run  = ["docker", "builder", "prune", "-f"]
trim = true

[leftovers]
path = "$TMPDIR/Deleting-*"
ask  = "2w"

[bun]
run = ["~/.bun/bin/bun", "pm", "cache", "rm"]
ask = true
`), "t.toml", testEnv)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Protect[0]; got != "/Users/test/.android/avd/agent_android.avd" {
		t.Errorf("protect = %q", got)
	}
	var names []string
	for _, r := range cfg.Rules {
		names = append(names, r.Name)
	}
	if got := strings.Join(names, ","); got != "derived-data,docker,leftovers,bun" {
		t.Errorf("rules out of file order: %s", got)
	}
	dd := cfg.Rules[0]
	if dd.Path != "/Users/test/Library/Developer/Xcode/DerivedData/*" || dd.Verdict != Trim ||
		dd.Age != 7*24*time.Hour || dd.Keep != 2 || dd.MinSize != 1_500_000_000 || dd.Cost != "a cold build" {
		t.Errorf("derived-data = %+v", dd)
	}
	if dd.Skip[0] != "*.noindex" || dd.Skip[1] != "/Users/test/Library/Developer/Xcode/DerivedData/Keep-*" {
		t.Errorf("skip = %v", dd.Skip)
	}
	if !cfg.Rules[1].IsCommand() || cfg.Rules[1].Verdict != Trim {
		t.Errorf("docker = %+v", cfg.Rules[1])
	}
	if got := cfg.Rules[2].Path; got != "/private/var/folders/ab/T/Deleting-*" {
		t.Errorf("$TMPDIR path = %q, want it through /private", got)
	}
	if got := cfg.Rules[3].Run[0]; got != "/Users/test/.bun/bin/bun" {
		t.Errorf("run ~ = %q", got)
	}
}

func TestEmptyConfigIsValid(t *testing.T) {
	cfg, err := Parse(nil, "t.toml", testEnv)
	if err != nil || len(cfg.Rules) != 0 {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
}

func TestParseErrors(t *testing.T) {
	cases := []struct{ name, toml, want string }{
		{"unknown rule key", "[a]\npath=\"~/x/*\"\ntrim=\"7d\"\nbogus=1", `unknown key "bogus"`},
		{"unknown top-level setting", `bogus = 1`, `unknown setting "bogus"`},
		{"free, which is gone", "free=\"100GB\"", "free is gone"},
		{"rule named free", "[free]\npath=\"~/x/*\"\ntrim=\"7d\"", "free is gone"},
		{"rule named protect", "[protect]\npath=\"~/x/*\"\ntrim=\"7d\"", "protect must be a list"},
		{"dotted rule name", "[node.modules]\npath=\"~/x/*\"\ntrim=\"7d\"", ""},
		{"quoted name with a space", "[\"my rule\"]\npath=\"~/x/*\"\ntrim=\"7d\"", "letters, digits"},
		{"neither path nor run", "[a]\ntrim=\"7d\"", "needs path"},
		{"both path and run", "[a]\npath=\"~/x/*\"\nrun=[\"x\"]\ntrim=\"7d\"", "not both"},
		{"neither trim nor ask", "[a]\npath=\"~/x/*\"", "exactly one of trim or ask"},
		{"both trim and ask", "[a]\npath=\"~/x/*\"\ntrim=\"7d\"\nask=\"7d\"", "exactly one of trim or ask"},
		{"path rule without a duration", "[a]\npath=\"~/x/*\"\ntrim=true", "takes an age"},
		{"run rule with a duration", "[a]\nrun=[\"x\"]\ntrim=\"7d\"", "takes trim = true"},
		{"run rule with false", "[a]\nrun=[\"x\"]\nask=false", "takes ask = true"},
		{"empty run", "[a]\nrun=[]\ntrim=true", "needs a command"},
		{"run as a string", "[a]\nrun=\"x\"\ntrim=true", ""},
		{"relative command", "[a]\nrun=[\"./cleanup\"]\ntrim=true", "PATH or an absolute path"},
		{"relative command in a folder", "[a]\nrun=[\"bin/cleanup\"]\ntrim=true", "PATH or an absolute path"},
		{"keep on a run rule", "[a]\nrun=[\"x\"]\ntrim=true\nkeep=1", "only to path rules"},
		{"keep zero", "[a]\npath=\"~/x/*\"\ntrim=\"7d\"\nkeep=0", "keep must be"},
		{"bad duration", "[a]\npath=\"~/x/*\"\ntrim=\"7days\"", "isn't a duration"},
		{"zero duration", "[a]\npath=\"~/x/*\"\ntrim=\"0d\"", "zero"},
		{"other variable", "[a]\npath=\"$HOME/x/*\"\ntrim=\"7d\"", "only ~ and $TMPDIR"},
		{"relative path", "[a]\npath=\"x/*\"\ntrim=\"7d\"", "must start with"},
		{"dot-dot", "[a]\npath=\"~/x/../y\"\ntrim=\"7d\"", "segments"},
		{"bad glob", "[a]\npath=\"~/x/[\"\ntrim=\"7d\"", "valid glob"},
		{"glob matching home children", "[a]\npath=\"~/*\"\ntrim=\"7d\"", "never removes"},
		{"exactly home", "[a]\npath=\"~\"\ntrim=\"7d\"", "never removes"},
		{"all of Library", "[a]\npath=\"~/Library/*\"\ntrim=\"7d\"", "never removes"},
		{"** under home", "[a]\npath=\"~/**/node_modules\"\ntrim=\"7d\"", "right under"},
		{"inside iCloud", "[a]\npath=\"~/Library/Mobile Documents/x/*\"\ntrim=\"7d\"", "never touches"},
		{"system folder", "[a]\npath=\"/System/Library/*\"\ntrim=\"7d\"", "never touches"},
		{"protect with a glob", "protect=[\"~/x/*\"]", "not globs"},
		{"duplicate rule", "[a]\nrun=[\"x\"]\ntrim=true\n[a]\nrun=[\"y\"]\ntrim=true", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Parse([]byte(c.toml), "t.toml", testEnv)
			if err == nil {
				t.Fatal("no error")
			}
			var ce *Error
			if !errors.As(err, &ce) {
				t.Fatalf("not a config error: %v", err)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Errorf("error = %q, want it to mention %q", err, c.want)
			}
		})
	}
}

func TestDurationsAndSizes(t *testing.T) {
	for in, want := range map[string]time.Duration{"30m": 30 * time.Minute, "12h": 12 * time.Hour, "7d": 168 * time.Hour, "2w": 336 * time.Hour} {
		if got, err := ParseDuration(in); err != nil || got != want {
			t.Errorf("%s = %v, %v", in, got, err)
		}
	}
	for in, want := range map[string]int64{"500MB": 500e6, "10GB": 10e9, "1.5GB": 1_500_000_000, "2TB": 2e12} {
		if got, err := ParseSize(in); err != nil || got != want {
			t.Errorf("%s = %v, %v", in, got, err)
		}
	}
}

// A number too big to count must be an error: wrapped around, an age turns negative and
// everything looks old.
func TestAgesAndSizesTooBigToCountAreErrors(t *testing.T) {
	for _, in := range []string{"999999d", "20000w", "99999999999999999999d", "9223372036854775807m"} {
		if got, err := ParseDuration(in); err == nil {
			t.Errorf("%s = %v, want an error", in, got)
		}
	}
	if got, err := ParseDuration("15000w"); err != nil || got <= 0 {
		t.Errorf("15000w = %v, %v", got, err)
	}
	for _, in := range []string{"99999999TB", "9223372036854775808KB", "1" + strings.Repeat("0", 400) + "GB"} {
		if got, err := ParseSize(in); err == nil {
			t.Errorf("%s = %v, want an error", in, got)
		}
	}
	if _, err := Parse([]byte("[a]\npath=\"~/x/*\"\ntrim=\"999999d\""), "f", Env{Home: "/Users/me"}); err == nil || !strings.Contains(err.Error(), "too long") {
		t.Errorf("got %v", err)
	}
}

func TestBelow(t *testing.T) {
	cfg, err := Parse([]byte(`
[npx]
path  = "~/.npm/_npx/*"
ask   = "7d"
below = "50GB"

[images]
run   = ["docker", "image", "prune"]
ask   = true
below = "20GB"
`), "t.toml", testEnv)
	if err != nil {
		t.Fatal(err)
	}
	npx := cfg.Rules[0]
	if npx.Below != 50e9 {
		t.Errorf("%+v", npx)
	}
	if cfg.Rules[1].Below != 20e9 {
		t.Errorf("%+v", cfg.Rules[1])
	}
}

func TestBelowErrors(t *testing.T) {
	for conf, want := range map[string]string{
		`[r]` + "\n" + `path = "~/c/*"` + "\n" + `ask = "7d"` + "\n" + `below = "lots"`:       "below:",
		`[r]` + "\n" + `run = ["x"]` + "\n" + `ask = true` + "\n" + `keep = 1`:                "apply only to path rules",
		`[r]` + "\n" + `run = ["bin/x"]` + "\n" + `ask = true`:                                "must be a command",
		`[r]` + "\n" + `path = "~/c/*"` + "\n" + `ask = "7d"` + "\n" + `label = ["jq", "{}"]`: "unknown key",
	} {
		if _, err := Parse([]byte(conf), "t.toml", testEnv); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %q", conf, err, want)
		}
	}
}
