package textutil

// Truncate adds an ellipsis if text exceeds the limit in Unicode characters.
func Truncate(text string, limit int) string {
	count := 0
	for offset := range text {
		if count == limit {
			return text[:offset] + "…"
		}
		count++
	}
	return text
}
