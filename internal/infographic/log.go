package infographic

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	MaxLogLines = 100
	MaxLogBytes = 10 * 1024
)

// LogEntry stores bounded execution logs for an article's most recent infographic job.
type LogEntry struct {
	ArticleID string    `firestore:"article_id" json:"article_id,omitempty"`
	Lines     []string  `firestore:"lines" json:"lines"`
	Truncated bool      `firestore:"truncated" json:"truncated"`
	UpdatedAt time.Time `firestore:"updated_at" json:"updated_at"`
}

// LogBuffer collects up to MaxLogLines lines and MaxLogBytes UTF-8 bytes (including
// newlines). Any lines beyond those limits are discarded and Truncated is set.
type LogBuffer struct {
	mu        sync.Mutex
	lines     []string
	bytes     int
	truncated bool
	now       func() time.Time
}

func NewLogBuffer() *LogBuffer {
	return &LogBuffer{now: time.Now}
}

// Add appends one or more lines (split on newlines) with a UTC RFC3339 prefix.
func (b *LogBuffer) Add(msg string) {
	if b == nil {
		return
	}
	now := time.Now
	if b.now != nil {
		now = b.now
	}
	ts := now().UTC().Format(time.RFC3339)
	normalized := strings.ReplaceAll(msg, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")

	b.mu.Lock()
	defer b.mu.Unlock()
	for _, raw := range strings.Split(normalized, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		entry := ts + " " + line
		cost := len(entry)
		if len(b.lines) > 0 {
			cost++ // newline separator when formatted
		}
		if len(b.lines) >= MaxLogLines || b.bytes+cost > MaxLogBytes {
			b.truncated = true
			return
		}
		b.lines = append(b.lines, entry)
		b.bytes += cost
	}
}

// Snapshot returns a copy of the collected log lines as a LogEntry.
func (b *LogBuffer) Snapshot(articleID string) LogEntry {
	if b == nil {
		return LogEntry{ArticleID: articleID, Lines: []string{}}
	}
	now := time.Now
	if b.now != nil {
		now = b.now
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	lines := make([]string, len(b.lines))
	copy(lines, b.lines)
	return LogEntry{
		ArticleID: articleID,
		Lines:     lines,
		Truncated: b.truncated,
		UpdatedAt: now().UTC(),
	}
}

type logBufferKey struct{}

// WithLogBuffer attaches a LogBuffer to ctx for recording infographic job events.
func WithLogBuffer(ctx context.Context, buf *LogBuffer) context.Context {
	if buf == nil {
		return ctx
	}
	return context.WithValue(ctx, logBufferKey{}, buf)
}

// Log appends a formatted message to the LogBuffer in ctx, if present.
func Log(ctx context.Context, format string, args ...any) {
	buf, _ := ctx.Value(logBufferKey{}).(*LogBuffer)
	if buf == nil {
		return
	}
	buf.Add(fmt.Sprintf(format, args...))
}

// TruncateUTF8 truncates s to at most maxBytes without splitting UTF-8 runes.
func TruncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
