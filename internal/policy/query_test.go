package policy

import (
	"strings"
	"testing"
)

func TestQueryTextPrependsInstruction(t *testing.T) {
	got := QueryText("why did we drop the scribe subagent?")
	if !strings.HasPrefix(got, "Instruct: ") {
		t.Fatalf("missing Instruct prefix: %q", got)
	}
	if !strings.HasSuffix(got, "\nQuery: why did we drop the scribe subagent?") {
		t.Fatalf("query not placed after Query: marker: %q", got)
	}
}
