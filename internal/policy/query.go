package policy

// QueryInstruction is the task instruction prepended to every recall query
// before embedding. Qwen3-Embedding is trained with an "Instruct: …\nQuery: "
// prefix on the query side only; documents (captured insights) are embedded
// bare. Sending bare queries works but leaves accuracy on the table: on the
// 2026-09-21 commit-corpus benchmark,
// the prefix lifted R@1 from 0.60 to 0.71 (ko) and 0.60 to 0.73 (en) with no
// change to stored vectors.
//
// The novelty gate in capture must NOT use this: it compares an insight
// against stored insights (document-to-document), and its thresholds are
// calibrated on bare embeddings.
const QueryInstruction = "Instruct: Given a question from a teammate, retrieve the team memory record that answers it\nQuery: "

// QueryText returns the text to embed for a recall query.
func QueryText(query string) string {
	return QueryInstruction + query
}
