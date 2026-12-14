package domain

import (
	"bytes"
	"encoding/json"
	"testing"
)

// Ungrouped, untimed results serialize without the optional hint fields.
func TestRecallEntryOmitsEmptyHints(t *testing.T) {
	raw, err := json.Marshal(RecallEntry{RecordID: "x", Insight: "i"})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"group"`, `"group_label"`, `"timestamp"`} {
		if bytes.Contains(raw, []byte(key)) {
			t.Errorf("%s serialized for an empty value: %s", key, raw)
		}
	}
}
