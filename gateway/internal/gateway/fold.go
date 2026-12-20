package gateway

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	foldMarkerFormat = "\n\n[... 中间已省略 %d 字符 ...]\n\n"
	foldHeadPercent  = 40
	foldMaxSnapRunes = 64
)

// FoldResult captures the deterministic output of head-tail text folding.
type FoldResult struct {
	Text          string
	Folded        bool
	OriginalChars int
	OmittedChars  int
}

// FoldHeadTail preserves the leading ~40% and trailing ~60% of text when its
// Unicode rune count exceeds maxChars, inserting a clear omission marker in the
// middle. Cut points snap to newline or whitespace boundaries within a small
// window without splitting UTF-8 runes, and the result is guaranteed to satisfy
// utf8.RuneCountInString(res.Text) <= maxChars for all maxChars > 0.
func FoldHeadTail(text string, maxChars int) FoldResult {
	origChars := utf8.RuneCountInString(text)
	if maxChars <= 0 || origChars <= maxChars {
		return FoldResult{
			Text:          text,
			Folded:        false,
			OriginalChars: origChars,
			OmittedChars:  0,
		}
	}

	// Upper bound on the full marker's rune length (omitted <= origChars).
	fullMarkerUpper := utf8.RuneCountInString(fmt.Sprintf(foldMarkerFormat, origChars))

	// Normal case: enough budget for the full omission marker plus head & tail.
	if maxChars >= fullMarkerUpper+4 {
		budget := maxChars - fullMarkerUpper
		headBudget := budget * foldHeadPercent / 100
		if headBudget < 1 {
			headBudget = 1
		}
		tailBudget := budget - headBudget
		if tailBudget < 1 {
			tailBudget = 1
			headBudget = budget - tailBudget
		}

		head, headRunes := sliceFirstRunes(text, headBudget)
		tail, tailRunes := sliceLastRunes(text, tailBudget)
		head, headRunes = snapHeadBoundary(head, headRunes)
		tail, tailRunes = snapTailBoundary(tail, tailRunes)

		omitted := origChars - headRunes - tailRunes
		if omitted < 1 {
			omitted = 1
		}
		marker := fmt.Sprintf(foldMarkerFormat, omitted)
		var b strings.Builder
		b.Grow(len(head) + len(marker) + len(tail))
		b.WriteString(head)
		b.WriteString(marker)
		b.WriteString(tail)
		return FoldResult{
			Text:          b.String(),
			Folded:        true,
			OriginalChars: origChars,
			OmittedChars:  omitted,
		}
	}

	// Tiny-limit fallbacks when maxChars cannot fit the full Chinese marker.
	switch {
	case maxChars >= 5:
		const shortMarker = "..."
		budget := maxChars - 3
		headBudget := budget * foldHeadPercent / 100
		if headBudget < 1 {
			headBudget = 1
		}
		tailBudget := budget - headBudget
		head, headRunes := sliceFirstRunes(text, headBudget)
		tail, tailRunes := sliceLastRunes(text, tailBudget)
		omitted := origChars - headRunes - tailRunes
		return FoldResult{
			Text:          head + shortMarker + tail,
			Folded:        true,
			OriginalChars: origChars,
			OmittedChars:  omitted,
		}
	case maxChars >= 3:
		const ellipsis = "…"
		headBudget := 1
		tailBudget := maxChars - 2
		head, headRunes := sliceFirstRunes(text, headBudget)
		tail, tailRunes := sliceLastRunes(text, tailBudget)
		omitted := origChars - headRunes - tailRunes
		return FoldResult{
			Text:          head + ellipsis + tail,
			Folded:        true,
			OriginalChars: origChars,
			OmittedChars:  omitted,
		}
	case maxChars == 2:
		head, headRunes := sliceFirstRunes(text, 1)
		tail, tailRunes := sliceLastRunes(text, 1)
		return FoldResult{
			Text:          head + tail,
			Folded:        true,
			OriginalChars: origChars,
			OmittedChars:  origChars - headRunes - tailRunes,
		}
	default: // maxChars == 1
		head, headRunes := sliceFirstRunes(text, 1)
		return FoldResult{
			Text:          head,
			Folded:        true,
			OriginalChars: origChars,
			OmittedChars:  origChars - headRunes,
		}
	}
}

func sliceFirstRunes(s string, maxRunes int) (string, int) {
	if maxRunes <= 0 || s == "" {
		return "", 0
	}
	count := 0
	idx := 0
	for idx < len(s) && count < maxRunes {
		_, size := utf8.DecodeRuneInString(s[idx:])
		idx += size
		count++
	}
	return s[:idx], count
}

func sliceLastRunes(s string, maxRunes int) (string, int) {
	if maxRunes <= 0 || s == "" {
		return "", 0
	}
	count := 0
	idx := len(s)
	for idx > 0 && count < maxRunes {
		_, size := utf8.DecodeLastRuneInString(s[:idx])
		idx -= size
		count++
	}
	return s[idx:], count
}

func snapHeadBoundary(head string, headRunes int) (string, int) {
	window := min(headRunes/4, foldMaxSnapRunes)
	if window <= 0 {
		return head, headRunes
	}
	minKeep := max(1, headRunes-window)
	idx := len(head)
	curRunes := headRunes
	spaceIdx, spaceRunes := -1, 0
	for idx > 0 && curRunes > minKeep {
		r, size := utf8.DecodeLastRuneInString(head[:idx])
		idx -= size
		curRunes--
		if r == '\n' {
			// Also trim preceding \r for CRLF lines if within minKeep.
			cutIdx, cutRunes := idx, curRunes
			if cutIdx > 0 && cutRunes > minKeep && head[cutIdx-1] == '\r' {
				cutIdx--
				cutRunes--
			}
			return head[:cutIdx], cutRunes
		}
		if spaceIdx < 0 && unicode.IsSpace(r) {
			spaceIdx, spaceRunes = idx, curRunes
		}
	}
	if spaceIdx >= 0 {
		return head[:spaceIdx], spaceRunes
	}
	return head, headRunes
}

func snapTailBoundary(tail string, tailRunes int) (string, int) {
	window := min(tailRunes/4, foldMaxSnapRunes)
	if window <= 0 {
		return tail, tailRunes
	}
	maxSkip := min(window, tailRunes-1)
	if maxSkip <= 0 {
		return tail, tailRunes
	}
	idx := 0
	skipped := 0
	spaceIdx, spaceRunes := -1, 0
	for idx < len(tail) && skipped < maxSkip {
		r, size := utf8.DecodeRuneInString(tail[idx:])
		idx += size
		skipped++
		remaining := tailRunes - skipped
		if remaining < 1 {
			break
		}
		if r == '\n' {
			return tail[idx:], remaining
		}
		if spaceIdx < 0 && unicode.IsSpace(r) {
			spaceIdx, spaceRunes = idx, remaining
		}
	}
	if spaceIdx >= 0 {
		return tail[spaceIdx:], spaceRunes
	}
	return tail, tailRunes
}
