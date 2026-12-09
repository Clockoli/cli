package attributionsource

// RequestExcerpt applies the index's exact request sanitization to one native
// text block. Consumers can identify the block that produced a selected index
// segment without duplicating or weakening the frozen index normalization.
func RequestExcerpt(text string) (string, error) {
	return sanitized(text, 480, map[string]int{}, map[string]int{})
}
