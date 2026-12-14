package domain

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestMakeErrorKeepsWrappedDomainContract(t *testing.T) {
	err := fmt.Errorf("console insert: %w", ErrConsoleUpgradeRequired)
	got := MakeError(err)
	body := got["error"].(map[string]any)
	if got["ok"] != false || body["code"] != CodeConsoleUpgradeRequired || body["message"] != ErrConsoleUpgradeRequired.Message || body["retryable"] != false || body["recovery_hint"] != ConsoleUpgradeRecoveryHint {
		t.Fatalf("wrapped response: %#v", got)
	}
}
func TestMakeErrorUnknownIsPermanentInternal(t *testing.T) {
	got := MakeError(errors.New("unexpected adapter failure"))
	body := got["error"].(map[string]any)
	if got["ok"] != false || body["code"] != CodeInternal || body["retryable"] != false || body["message"] != "unexpected adapter failure" {
		t.Fatalf("unknown response: %#v", got)
	}
}

func TestRecallDedupRefusalContract(t *testing.T) {
	body := MakeError(fmt.Errorf("recall: %w", ErrRecallLooksLikeDedup))["error"].(map[string]any)
	if body["code"] != "RECALL_LOOKS_LIKE_DEDUP" || body["retryable"] != false || body["recovery_hint"] != RecallDedupRecoveryHint {
		t.Fatalf("refusal = %#v", body)
	}
	if strings.TrimSpace(ErrRecallLooksLikeDedup.Message) == "" || body["message"] != ErrRecallLooksLikeDedup.Message {
		t.Fatalf("refusal message = %#v", body["message"])
	}
	for _, want := range []string{"plaintext", "separate record", "once", "again when it changes", "ask a question"} {
		if !strings.Contains(RecallDedupRecoveryHint, want) {
			t.Errorf("hint lacks %q", want)
		}
	}
}
