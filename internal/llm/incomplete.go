package llm

// IncompleteResponseError reports a response the provider cut off before any
// output. The request was still processed and billed, so callers that only
// needed it to reach the provider (prompt-cache keepalive) can read Usage.
type IncompleteResponseError struct {
	Message string
	Usage   TokenUsage
}

func (e *IncompleteResponseError) Error() string {
	return e.Message
}
