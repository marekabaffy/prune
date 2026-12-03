// Package config reads prune's TOML file and checks it strictly: anything the README calls an
// error stops prune before it looks at the disk.
package config

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/bmatcuk/doublestar/v4"

	"github.com/marekabaffy/prune/internal/guard"
)

// Verdict is what a rule does with an item that qualifies.
type Verdict string

const (
	Trim Verdict = "trim"
	Ask  Verdict = "ask"
)

// Rule is one named table of the config, with every path already expanded.
type Rule struct {
	Name          string
	Path          string   // glob, absolute; empty for a command rule
	Run           []string // command; empty for a folder rule
	Verdict       Verdict
	Age           time.Duration // folder rules only
	Keep          int
	Skip          []string
	UnlessRunning []string
	MinSize       int64
	Below         int64 // bytes; offered only with less free space than this, 0 when unset
	Cost          string
}

// IsCommand reports whether the rule runs a command rather than matching folders.
func (r Rule) IsCommand() bool { return len(r.Run) > 0 }

// Config is the whole file.
type Config struct {
	File    string
	Protect []string
	Rules   []Rule // in file order
}

// Env holds what path expansion needs, so tests can supply their own.
type Env struct {
	Home    string
	TempDir string
}

// Error is a config problem, reported with exit status 2.
type Error struct {
	File, Rule, Msg string
}

func (e *Error) Error() string {
	if e.Rule != "" {
		return fmt.Sprintf("%s: [%s]: %s", e.File, e.Rule, e.Msg)
	}
	return fmt.Sprintf("%s: %s", e.File, e.Msg)
}

// Load reads and checks the file at path.
func Load(path string, env Env) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, &Error{File: path, Msg: "no config file here; see the README for one to start from"}
		}
		return nil, &Error{File: path, Msg: err.Error()}
	}
	return Parse(data, path, env)
}

type rawRule struct {
	Path          *string  `toml:"path"`
	Run           []string `toml:"run"`
	Trim          any      `toml:"trim"`
	Ask           any      `toml:"ask"`
	Keep          *int64   `toml:"keep"`
	Skip          []string `toml:"skip"`
	UnlessRunning []string `toml:"unless_running"`
	MinSize       *string  `toml:"min_size"`
	Below         *string  `toml:"below"`
	Cost          *string  `toml:"cost"`
}

var nameRE = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// Parse checks data as the contents of file.
func Parse(data []byte, file string, env Env) (*Config, error) {
	var raw map[string]toml.Primitive
	md, err := toml.Decode(string(data), &raw)
	if err != nil {
		return nil, &Error{File: file, Msg: err.Error()}
	}
	cfg := &Config{File: file}
	fail := func(rule, format string, a ...any) error {
		return &Error{File: file, Rule: rule, Msg: fmt.Sprintf(format, a...)}
	}

	for _, key := range md.Keys() {
		if len(key) != 1 {
			continue
		}
		name := key[0]
		prim := raw[name]
		switch name {
		case "free":
			return nil, fail("", `free is gone: give each rule that should wait for low space a below (a rule can't be named "free")`)
		case "protect":
			var list []string
			if err := md.PrimitiveDecode(prim, &list); err != nil {
				return nil, fail("", `protect must be a list of paths (a rule can't be named "protect")`)
			}
			for _, p := range list {
				abs, err := expand(p, env)
				if err != nil {
					return nil, fail("", "protect %q: %v", p, err)
				}
				if strings.ContainsAny(abs, "*?[{") {
					return nil, fail("", "protect %q: give folders, not globs", p)
				}
				cfg.Protect = append(cfg.Protect, abs)
			}
		default:
			if md.Type(name) != "Hash" {
				return nil, fail("", "unknown setting %q: a rule is a table, written [%s]", name, name)
			}
			if !nameRE.MatchString(name) {
				return nil, fail(name, "a rule name may use only letters, digits, - and _")
			}
			var rr rawRule
			if err := md.PrimitiveDecode(prim, &rr); err != nil {
				return nil, fail(name, "%v", err)
			}
			rule, err := buildRule(name, rr, env)
			if err != nil {
				return nil, fail(name, "%v", err)
			}
			cfg.Rules = append(cfg.Rules, rule)
		}
	}

	if und := md.Undecoded(); len(und) > 0 {
		k := und[0]
		if len(k) >= 2 {
			if md.Type(k...) == "Hash" {
				return nil, fail(k[0], "%q is a table inside the rule; rule names can't contain dots", k.String())
			}
			return nil, fail(k[0], "unknown key %q", strings.Join(k[1:], "."))
		}
		return nil, fail("", "unknown key %q", k.String())
	}
	return cfg, nil
}

func buildRule(name string, rr rawRule, env Env) (Rule, error) {
	r := Rule{Name: name}
	hasPath, hasRun := rr.Path != nil, rr.Run != nil
	switch {
	case hasPath && hasRun:
		return r, errors.New("give either path or run, not both")
	case !hasPath && !hasRun:
		return r, errors.New("needs path (folders to judge) or run (a command)")
	}
	if (rr.Trim != nil) == (rr.Ask != nil) {
		return r, errors.New("needs exactly one of trim or ask")
	}
	value := rr.Trim
	r.Verdict = Trim
	if rr.Ask != nil {
		value, r.Verdict = rr.Ask, Ask
	}
	if rr.Cost != nil {
		r.Cost = *rr.Cost
	}
	for _, w := range rr.UnlessRunning {
		if strings.TrimSpace(w) == "" {
			return r, errors.New("unless_running has an empty entry")
		}
	}
	r.UnlessRunning = rr.UnlessRunning
	if rr.Below != nil {
		n, err := ParseSize(*rr.Below)
		if err != nil {
			return r, fmt.Errorf("below: %v", err)
		}
		r.Below = n
	}

	if hasRun {
		if b, ok := value.(bool); !ok || !b {
			return r, fmt.Errorf("a run rule takes %s = true; the tool decides what is old", r.Verdict)
		}
		if rr.Keep != nil || rr.Skip != nil || rr.MinSize != nil {
			return r, errors.New("keep, skip and min_size apply only to path rules")
		}
		run, err := buildCommand(rr.Run, env)
		r.Run = run
		return r, err
	}

	s, ok := value.(string)
	if !ok {
		return r, fmt.Errorf(`a path rule takes an age, such as %s = "7d"`, r.Verdict)
	}
	age, err := ParseDuration(s)
	if err != nil {
		return r, fmt.Errorf("%s: %v", r.Verdict, err)
	}
	r.Age = age
	if r.Path, err = expand(*rr.Path, env); err != nil {
		return r, fmt.Errorf("path: %v", err)
	}
	if !doublestar.ValidatePattern(r.Path) {
		return r, fmt.Errorf("path %q isn't a valid glob", *rr.Path)
	}
	if err := checkReach(r.Path, env); err != nil {
		return r, fmt.Errorf("path %q %v", *rr.Path, err)
	}
	if rr.Keep != nil {
		if *rr.Keep < 1 {
			return r, errors.New("keep must be 1 or more")
		}
		r.Keep = int(*rr.Keep)
	}
	for _, s := range rr.Skip {
		if strings.Contains(s, "/") {
			if s, err = expand(s, env); err != nil {
				return r, fmt.Errorf("skip: %v", err)
			}
		}
		if !doublestar.ValidatePattern(s) {
			return r, fmt.Errorf("skip %q isn't a valid glob", s)
		}
		r.Skip = append(r.Skip, s)
	}
	if rr.MinSize != nil {
		if r.MinSize, err = ParseSize(*rr.MinSize); err != nil {
			return r, fmt.Errorf("min_size: %v", err)
		}
	}
	return r, nil
}

// buildCommand checks a command given as a list of arguments and expands a leading ~/.
func buildCommand(args []string, env Env) ([]string, error) {
	if len(args) == 0 || args[0] == "" {
		return nil, errors.New("run needs a command")
	}
	if c := args[0]; strings.Contains(c, "/") && !strings.HasPrefix(c, "/") && !strings.HasPrefix(c, "~/") {
		return nil, fmt.Errorf("run: %q must be a command on your PATH or an absolute path", c)
	}
	out := make([]string, 0, len(args))
	for _, a := range args {
		if strings.HasPrefix(a, "~/") {
			a = filepath.Join(env.Home, a[2:])
		}
		out = append(out, a)
	}
	return out, nil
}

// expand turns ~ and $TMPDIR into absolute paths and refuses anything else that could be
// read two ways.
func expand(p string, env Env) (string, error) {
	// Checked as written: joining paths below would clean these away.
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." || seg == "." {
			return "", errors.New("can't contain . or .. segments")
		}
	}
	switch {
	case p == "~":
		p = env.Home
	case strings.HasPrefix(p, "~/"):
		p = filepath.Join(env.Home, p[2:])
	case p == "$TMPDIR" || strings.HasPrefix(p, "$TMPDIR/"):
		if env.TempDir == "" {
			return "", errors.New("$TMPDIR is not known on this Mac")
		}
		p = filepath.Join(env.TempDir, strings.TrimPrefix(p, "$TMPDIR"))
	}
	if strings.Contains(p, "$") {
		return "", errors.New("only ~ and $TMPDIR expand; other variables aren't allowed")
	}
	if !filepath.IsAbs(p) {
		return "", errors.New("must start with /, ~/ or $TMPDIR")
	}
	return systemAliases(filepath.Clean(p)), nil
}

// systemAliases rewrites the links macOS ships at the top of the disk to the real folders,
// because prune never follows a link while matching ($TMPDIR is under /var, a link to
// /private/var).
func systemAliases(p string) string {
	for _, top := range []string{"/var", "/tmp", "/etc"} {
		if p == top || strings.HasPrefix(p, top+"/") {
			return "/private" + p
		}
	}
	return p
}

// ParseDuration reads 30m, 12h, 7d or 2w. A day is 24 hours.
func ParseDuration(s string) (time.Duration, error) {
	m := regexp.MustCompile(`^(\d+)(m|h|d|w)$`).FindStringSubmatch(s)
	if m == nil {
		return 0, fmt.Errorf("%q isn't a duration; use a number and m, h, d or w, such as \"7d\"", s)
	}
	unit := map[string]time.Duration{"m": time.Minute, "h": time.Hour, "d": 24 * time.Hour, "w": 7 * 24 * time.Hour}[m[2]]
	// An age too long to count would wrap around to a negative one, and everything would be old.
	n, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil || n > int64(math.MaxInt64/unit) {
		return 0, fmt.Errorf("%q is too long; the longest age is about 290 years", s)
	}
	if n == 0 {
		return 0, fmt.Errorf("%q is zero; give an age above zero", s)
	}
	return time.Duration(n) * unit, nil
}

// ParseSize reads decimal sizes like Finder's: 500MB, 1.5GB, 2TB.
func ParseSize(s string) (int64, error) {
	m := regexp.MustCompile(`^(\d+(?:\.\d+)?)\s*(KB|MB|GB|TB)$`).FindStringSubmatch(s)
	if m == nil {
		return 0, fmt.Errorf("%q isn't a size; use KB, MB, GB or TB, such as \"100GB\"", s)
	}
	f, _ := strconv.ParseFloat(m[1], 64)
	unit := map[string]float64{"KB": 1e3, "MB": 1e6, "GB": 1e9, "TB": 1e12}[m[2]]
	if f*unit >= math.MaxInt64 {
		return 0, fmt.Errorf("%q is too large", s)
	}
	return int64(f * unit), nil
}

// checkReach refuses a glob that could match a folder prune never removes.
func checkReach(pattern string, env Env) error {
	return guard.New(env.Home, nil).CheckPattern(pattern)
}
