package config

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// Every recipe shipped in the repo must load as written, and names must be unique across
// files, since people paste several into one config.
func TestRecipesLoad(t *testing.T) {
	files, err := filepath.Glob("../../recipes/*.toml")
	if err != nil || len(files) == 0 {
		t.Fatalf("no recipes found: %v", err)
	}
	seen := map[string]string{}
	for _, f := range files {
		cfg, err := Load(f, testEnv)
		if err != nil {
			t.Errorf("%v", err)
			continue
		}
		if len(cfg.Rules) == 0 {
			t.Errorf("%s has no rules", f)
		}
		for _, r := range cfg.Rules {
			if other, dup := seen[r.Name]; dup {
				t.Errorf("[%s] is in both %s and %s", r.Name, other, f)
			}
			seen[r.Name] = f
		}
	}
}

func TestReadmeExamplesLoad(t *testing.T) {
	data, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	blocks := regexp.MustCompile("(?s)```toml\n(.*?)```").FindAllSubmatch(data, -1)
	if len(blocks) == 0 {
		t.Fatal("no toml blocks in the README")
	}
	for _, b := range blocks {
		if _, err := Parse(b[1], "README.md", testEnv); err != nil {
			t.Error(err)
		}
	}
}
