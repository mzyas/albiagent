package provider

// uncachedInput is the part of an input token count that the provider did not serve from its cache.
//
// types.Usage.InputTokens means exactly this: the session adds CacheReadTokens back to get the size of
// the context (Anthropic reports its input that way). The OpenAI-style and Google protocols count the
// cached tokens inside the input total instead, so an adapter for them passes its total through here
// before it reports; otherwise every cached token would be counted twice, in the context size and so in
// when the history is compacted.
func uncachedInput(total int, cached *int) int {
	if cached == nil {
		return total
	}
	return max(total-*cached, 0)
}
