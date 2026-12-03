package domain

// RuneError — the MCP error taxonomy.
//
// The vector-backend codes are RUNESPACE_*; they were ENVECTOR_* in the
// enVector era before mcp's direct link to the vector engine was removed (mcp
// now reaches it only via the console).

import "errors"

// Code enum.
const (
	CodeInternal               = "INTERNAL_ERROR"
	CodeConsoleConnection      = "CONSOLE_CONNECTION_ERROR"
	CodeConsoleUpgradeRequired = "CONSOLE_UPGRADE_REQUIRED"
	CodeConsoleDecryption      = "CONSOLE_DECRYPTION_ERROR"
	CodeRunespaceConnection    = "RUNESPACE_CONNECTION_ERROR"
	CodeRunespaceInsert        = "RUNESPACE_INSERT_ERROR"
	CodePipelineNotReady       = "PIPELINE_NOT_READY"
	CodeInvalidInput           = "INVALID_INPUT"
	CodeTopKLimit              = "TOPK_LIMIT"           // top_k exceeds the console token's role limit (distinct from generic INVALID_INPUT)
	CodeEmbedderUnreachable    = "EMBEDDER_UNREACHABLE" // Go-specific
	CodeEmptyEmbedText         = "EMPTY_EMBED_TEXT"     // dedicated code for missing embed text
	// CodeRegistrationConsumed — a registration string's one-time handle was
	// redeemed but persisting the resolved credentials failed afterward. The
	// handle is spent, so retrying the same string is futile: a fresh invite is
	// required. Not retryable.
	CodeRegistrationConsumed = "REGISTRATION_CONSUMED"
	// CodeRecallLooksLikeDedup — recall refused locally because its query
	// nearly repeats an insight captured or recalled in this session.
	CodeRecallLooksLikeDedup = "RECALL_LOOKS_LIKE_DEDUP"
)

// RuneError — MCP error response body.
type RuneError struct {
	Code         string `json:"code"`
	Message      string `json:"message"`
	Retryable    bool   `json:"retryable"`
	RecoveryHint string `json:"recovery_hint,omitempty"`
}

func (e *RuneError) Error() string { return e.Message }

// ConsoleUpgradeRecoveryHint gives executable refresh paths after upgrading.
const ConsoleUpgradeRecoveryHint = "Upgrade Console and rune-mcp, then run /rune:deactivate followed by /rune:activate to refresh the agent manifest. Alternatively reconnect with /mcp or start a new session. Check diagnostics for metadata_envelope_v2 before submitting capture again."

// RecallDedupRecoveryHint explains a RECALL_LOOKS_LIKE_DEDUP refusal.
const RecallDedupRecoveryHint = "Recall sends its query vector in plaintext, so it is never a duplicate check. Every capture is stored as a separate record: capture a decision once, and capture it again when it changes. To look something up, ask a question instead of repeating an insight."

// Predefined errors.
var (
	ErrConsoleUpgradeRequired = &RuneError{Code: CodeConsoleUpgradeRequired, Message: "Console does not support the required metadata_envelope_v2 capture format", Retryable: false, RecoveryHint: ConsoleUpgradeRecoveryHint}
	ErrInternal               = &RuneError{Code: CodeInternal, Retryable: false}
	ErrConsoleConnection      = &RuneError{Code: CodeConsoleConnection, Retryable: true}
	ErrConsoleDecryption      = &RuneError{Code: CodeConsoleDecryption, Retryable: false}
	ErrRunespaceConnection    = &RuneError{Code: CodeRunespaceConnection, Retryable: true}
	ErrRunespaceInsert        = &RuneError{Code: CodeRunespaceInsert, Retryable: true}
	ErrPipelineNotReady       = &RuneError{Code: CodePipelineNotReady, Retryable: false}
	ErrInvalidInput           = &RuneError{Code: CodeInvalidInput, Retryable: false}
	ErrTopKLimit              = &RuneError{Code: CodeTopKLimit, Retryable: false}
	ErrEmbedderUnreachable    = &RuneError{Code: CodeEmbedderUnreachable, Retryable: true}
	ErrEmptyEmbedText         = &RuneError{Code: CodeEmptyEmbedText, Retryable: false}
	ErrRecallLooksLikeDedup   = &RuneError{Code: CodeRecallLooksLikeDedup, Message: "Recall refused locally: the query nearly repeats an insight captured or recalled in this session", Retryable: false, RecoveryHint: RecallDedupRecoveryHint}
)

// MakeError wraps an error as an MCP response.
func MakeError(err error) map[string]any {
	var runeErr *RuneError
	if errors.As(err, &runeErr) {
		errMap := map[string]any{
			"code":      runeErr.Code,
			"message":   runeErr.Message,
			"retryable": runeErr.Retryable,
		}
		if runeErr.RecoveryHint != "" {
			errMap["recovery_hint"] = runeErr.RecoveryHint
		}
		return map[string]any{
			"ok":    false,
			"error": errMap,
		}
	}
	return map[string]any{
		"ok": false,
		"error": map[string]any{
			"code":      CodeInternal,
			"message":   err.Error(),
			"retryable": false,
		},
	}
}
