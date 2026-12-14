package mcp_test

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Every capture is stored as its own record; no text may say otherwise.
var serverDedupClaim = regexp.MustCompile(`(?i)` +
	`(dropped|deduplicated|deduped|filtered|removed|suppressed|skipped)\s+server[- ]side` +
	`|server[- ]side\s+(dedup|filter|drop)` +
	`|server\s+(drops|dedupes|deduplicates|filters|suppresses|skips)\b` +
	`|drops\s+near[- ]duplicates?` +
	`|(near[- ])?duplicates?(\s+(captures?|records?|insights?))?\s+(are|is|get|will\s+be)\s+(dropped|filtered|suppressed|removed|skipped|rejected|merged|discarded|ignored)` +
	`|costs\s+nothing` +
	`|novelty\s+gate` +
	`|novelty\.related` +
	`|near[- ]duplicate\s+of`)

func listTools(t *testing.T) []*sdkmcp.Tool {
	t.Helper()
	result, err := newSession(t).ListTools(t.Context(), &sdkmcp.ListToolsParams{})
	if err != nil {
		t.Fatal(err)
	}
	return result.Tools
}

func TestToolTextMakesNoServerDedupClaim(t *testing.T) {
	for _, tool := range listTools(t) {
		raw, err := json.Marshal(tool)
		if err != nil {
			t.Fatal(err)
		}
		text := string(raw)
		if m := serverDedupClaim.FindString(text); m != "" {
			t.Errorf("%s claims server-side deduplication: %q", tool.Name, m)
		}
		if strings.Contains(strings.ToLower(text), "novelty") {
			t.Errorf("%s mentions novelty", tool.Name)
		}
	}
}

func TestCaptureDescriptionSaysEveryCallIsStored(t *testing.T) {
	for _, tool := range listTools(t) {
		if tool.Name != "capture" {
			continue
		}
		text := strings.ToLower(tool.Description)
		for _, want := range []string{"separate record", "nothing is deduplicated", "once", "again when it changes"} {
			if !strings.Contains(text, want) {
				t.Errorf("capture description lacks %q", want)
			}
		}
		return
	}
	t.Fatal("capture tool not registered")
}

func TestSourceTextMakesNoServerDedupClaim(t *testing.T) {
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(path, "_test.go") || !(strings.HasSuffix(path, ".go") || strings.HasSuffix(path, ".md")) {
			return nil
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if m := serverDedupClaim.Find(body); m != nil {
			t.Errorf("%s claims server-side deduplication: %q", path, m)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func toolDescription(t *testing.T, name string) string {
	t.Helper()
	for _, tool := range listTools(t) {
		if tool.Name == name {
			return strings.ToLower(tool.Description)
		}
	}
	t.Fatalf("%s tool not registered", name)
	return ""
}

func TestRecallDescriptionDisclosesRefusalAndGroups(t *testing.T) {
	d := toolDescription(t, "recall")
	for _, want := range []string{"refused locally", "share a `group`", "newest first"} {
		if !strings.Contains(d, want) {
			t.Errorf("recall description lacks %q", want)
		}
	}
}

func TestCaptureDescriptionMentionsRelatedAndProactive(t *testing.T) {
	d := toolDescription(t, "capture")
	for _, want := range []string{"`related`", "proactively"} {
		if !strings.Contains(d, want) {
			t.Errorf("capture description lacks %q", want)
		}
	}
}
