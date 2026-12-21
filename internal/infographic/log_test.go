package infographic

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestLogBufferLimits(t *testing.T) {
	fixed := time.Date(2026, 12, 21, 3, 0, 0, 0, time.UTC)

	t.Run("enforces max 100 lines", func(t *testing.T) {
		b := NewLogBuffer()
		b.now = func() time.Time { return fixed }
		for i := 0; i < 120; i++ {
			b.Add(fmt.Sprintf("line %d", i))
		}
		entry := b.Snapshot("art-1")
		if len(entry.Lines) != MaxLogLines {
			t.Fatalf("got %d lines, want %d", len(entry.Lines), MaxLogLines)
		}
		if !entry.Truncated {
			t.Fatal("expected Truncated=true")
		}
		if got := len(strings.Join(entry.Lines, "\n")); got > MaxLogBytes {
			t.Fatalf("byte size %d exceeds %d", got, MaxLogBytes)
		}
	})

	t.Run("enforces max 10KB with multibyte UTF-8", func(t *testing.T) {
		b := NewLogBuffer()
		b.now = func() time.Time { return fixed }
		chunk := strings.Repeat("あ", 200) // 600 bytes per line
		for i := 0; i < 30; i++ {
			b.Add(chunk)
		}
		entry := b.Snapshot("art-2")
		if !entry.Truncated {
			t.Fatal("expected Truncated=true")
		}
		if got := len(strings.Join(entry.Lines, "\n")); got > MaxLogBytes {
			t.Fatalf("byte size %d exceeds %d", got, MaxLogBytes)
		}
		if len(entry.Lines) == 0 || len(entry.Lines) >= 30 {
			t.Fatalf("unexpected line count %d", len(entry.Lines))
		}
	})

	t.Run("context helper records messages and ignores nil buffer", func(t *testing.T) {
		Log(context.Background(), "ignored %d", 1)
		b := NewLogBuffer()
		b.now = func() time.Time { return fixed }
		ctx := WithLogBuffer(context.Background(), b)
		Log(ctx, "started model=%s", "gemini-3-pro-image")
		entry := b.Snapshot("art-3")
		if entry.Truncated || len(entry.Lines) != 1 {
			t.Fatalf("unexpected entry: %+v", entry)
		}
		if !strings.Contains(entry.Lines[0], "started model=gemini-3-pro-image") {
			t.Fatalf("unexpected line: %q", entry.Lines[0])
		}
	})
}

func TestTruncateUTF8(t *testing.T) {
	s := "あいうえお" // 15 bytes
	got := TruncateUTF8(s, 7)
	if got != "あい" {
		t.Fatalf("got %q, want %q", got, "あい")
	}
}
