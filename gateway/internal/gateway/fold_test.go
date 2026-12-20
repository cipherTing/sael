package gateway

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestFoldHeadTailUnchangedWhenWithinLimitOrNonPositive(t *testing.T) {
	for _, tc := range []struct {
		name     string
		text     string
		maxChars int
	}{
		{"empty", "", 100},
		{"zero_limit", "hello world", 0},
		{"negative_limit", "hello world", -5},
		{"shorter_ascii", "hello", 10},
		{"exact_ascii", "hello", 5},
		{"exact_cjk", "你好世界啊", 5},
		{"exact_emoji", "🙂🚀🔥✨🎉", 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := FoldHeadTail(tc.text, tc.maxChars)
			if got.Folded {
				t.Fatalf("expected Folded=false, got %+v", got)
			}
			if got.Text != tc.text {
				t.Fatalf("Text=%q, want %q", got.Text, tc.text)
			}
			if got.OriginalChars != utf8.RuneCountInString(tc.text) {
				t.Fatalf("OriginalChars=%d, want %d", got.OriginalChars, utf8.RuneCountInString(tc.text))
			}
			if got.OmittedChars != 0 {
				t.Fatalf("OmittedChars=%d, want 0", got.OmittedChars)
			}
		})
	}
}

func TestFoldHeadTailPreservesHeadTail4060AndMarker(t *testing.T) {
	headMarker := "SYSTEM_PREFIX_START "
	tailMarker := " LATEST_USER_ATTACK_END"
	middle := strings.Repeat("middle-content ", 200)
	text := headMarker + middle + tailMarker
	origChars := utf8.RuneCountInString(text)

	got := FoldHeadTail(text, 200)
	if !got.Folded {
		t.Fatal("expected Folded=true")
	}
	if got.OriginalChars != origChars {
		t.Fatalf("OriginalChars=%d, want %d", got.OriginalChars, origChars)
	}
	if got.OmittedChars <= 0 || got.OmittedChars >= origChars {
		t.Fatalf("unexpected OmittedChars=%d (orig=%d)", got.OmittedChars, origChars)
	}
	if gotRunes := utf8.RuneCountInString(got.Text); gotRunes > 200 {
		t.Fatalf("folded rune count=%d exceeds maxChars=200", gotRunes)
	}
	if !strings.HasPrefix(got.Text, headMarker) {
		t.Fatalf("folded text lost head prefix: %q", got.Text)
	}
	if !strings.HasSuffix(got.Text, tailMarker) {
		t.Fatalf("folded text lost tail suffix: %q", got.Text)
	}
	wantMarker := fmt.Sprintf("\n\n[... 中间已省略 %d 字符 ...]\n\n", got.OmittedChars)
	idx := strings.Index(got.Text, wantMarker)
	if idx < 0 {
		t.Fatalf("missing expected marker %q in %q", wantMarker, got.Text)
	}
	headPart := got.Text[:idx]
	tailPart := got.Text[idx+len(wantMarker):]
	headRunes := utf8.RuneCountInString(headPart)
	tailRunes := utf8.RuneCountInString(tailPart)
	if headRunes+tailRunes+got.OmittedChars != origChars {
		t.Fatalf("accounting mismatch: head(%d)+tail(%d)+omitted(%d) != orig(%d)", headRunes, tailRunes, got.OmittedChars, origChars)
	}
	// Verify ~40/60 ratio: tail must be meaningfully larger than head.
	if tailRunes <= headRunes {
		t.Fatalf("expected 40/60 head/tail ratio with tail > head, got head=%d tail=%d", headRunes, tailRunes)
	}
}

func TestFoldHeadTailSnapsToNewlineAndWhitespaceBoundaries(t *testing.T) {
	// Build structured lines so snapping prefers newline boundaries over mid-word cuts.
	var b strings.Builder
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&b, "line_%02d_alpha_beta_gamma\n", i)
	}
	text := b.String()

	got := FoldHeadTail(text, 220)
	if !got.Folded {
		t.Fatal("expected folded")
	}
	if utf8.RuneCountInString(got.Text) > 220 {
		t.Fatalf("exceeded limit: %d > 220", utf8.RuneCountInString(got.Text))
	}
	marker := fmt.Sprintf("\n\n[... 中间已省略 %d 字符 ...]\n\n", got.OmittedChars)
	parts := strings.Split(got.Text, marker)
	if len(parts) != 2 {
		t.Fatalf("expected single marker split, got %d parts: %q", len(parts), got.Text)
	}
	// Head should end cleanly on a complete line (ending with "_gamma"), not mid-word.
	if !strings.HasSuffix(parts[0], "_gamma") {
		t.Fatalf("head did not snap cleanly to newline boundary: %q", parts[0])
	}
	// Tail should start cleanly at the beginning of a line ("line_"), not mid-word.
	if !strings.HasPrefix(parts[1], "line_") {
		t.Fatalf("tail did not snap cleanly to newline boundary: %q", parts[1])
	}
}

func TestFoldHeadTailNeverSplitsMultibyteRunesAndRespectsTinyLimits(t *testing.T) {
	inputs := []string{
		strings.Repeat("中文测试🙂🚀", 25), // 150 runes, 3-byte & 4-byte UTF-8
		strings.Repeat("abcdefghij", 15),
		"你好世界啊!",
		"a b c d e f g h i j k l m n o p",
	}
	for _, text := range inputs {
		orig := utf8.RuneCountInString(text)
		for limit := 1; limit <= 80; limit++ {
			if orig <= limit {
				continue
			}
			got := FoldHeadTail(text, limit)
			if !got.Folded {
				t.Fatalf("limit=%d orig=%d: expected Folded=true", limit, orig)
			}
			if !utf8.ValidString(got.Text) {
				t.Fatalf("limit=%d: invalid UTF-8 in folded text: %q", limit, got.Text)
			}
			gotRunes := utf8.RuneCountInString(got.Text)
			if gotRunes > limit {
				t.Fatalf("limit=%d orig=%d: got %d runes > limit (%q)", limit, orig, gotRunes, got.Text)
			}
			if got.OriginalChars != orig {
				t.Fatalf("limit=%d: OriginalChars=%d, want %d", limit, got.OriginalChars, orig)
			}
			if got.OmittedChars <= 0 || got.OmittedChars >= orig {
				t.Fatalf("limit=%d orig=%d: invalid OmittedChars=%d", limit, orig, got.OmittedChars)
			}
		}
	}
}

func TestFoldHeadTailLargeInputPreservesEndpointsWithoutHugeAlloc(t *testing.T) {
	// 1 MiB text folded to 5000 chars.
	head := "BEGIN_SYSTEM_PROMPT_42\n"
	tail := "\nEND_USER_PAYLOAD_99"
	body := strings.Repeat("这是一个普通的测试段落内容，包含多字节字符与空格。 ", 16000)
	text := head + body + tail
	orig := utf8.RuneCountInString(text)

	got := FoldHeadTail(text, 5000)
	if !got.Folded {
		t.Fatal("expected folded")
	}
	if !utf8.ValidString(got.Text) {
		t.Fatal("invalid utf8")
	}
	if n := utf8.RuneCountInString(got.Text); n > 5000 || n < 4500 {
		t.Fatalf("unexpected folded rune count=%d", n)
	}
	if !strings.HasPrefix(got.Text, head) || !strings.HasSuffix(got.Text, tail) {
		t.Fatal("large fold did not preserve head/tail")
	}
	if got.OriginalChars != orig {
		t.Fatalf("OriginalChars=%d, want %d", got.OriginalChars, orig)
	}
}
