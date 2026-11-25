package testutil

import (
	"testing"

	"github.com/infrapad/infrapad/server/pkg/content"
)

// SourceSpans checks the source-aware presentation text of record: every
// <infrapad-source> path resolves to an existing source, and the text of
// each non-atomic leaf element is exactly the source string. It returns
// all spans flattened in document order.
func SourceSpans(t testing.TB, record content.Record, markup string) []content.SourceSpan {
	t.Helper()
	spans, _, err := content.ParseSourceMarkup(markup)
	NoErr(t, err)
	var flat []content.SourceSpan
	var walk func([]content.SourceSpan)
	walk = func(spans []content.SourceSpan) {
		for _, span := range spans {
			flat = append(flat, span)
			path, err := content.ParseSourcePath(span.Path)
			NoErr(t, err)
			values, err := content.ResolveSourceValues(record, path)
			NoErr(t, err)
			if len(values) == 0 {
				t.Fatalf("source %q does not exist", span.Path)
			}
			if len(span.Children) == 0 && !span.Atomic {
				if len(values) != 1 || values[0] != span.Text {
					t.Fatalf("source %q text %q does not match %v", span.Path, span.Text, values)
				}
			}
			walk(span.Children)
		}
	}
	walk(spans)
	return flat
}
