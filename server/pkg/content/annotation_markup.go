package content

// Presentation source mappings use the host-owned element
//
//	<infrapad-source path="/items/@key/content/body">…</infrapad-source>
//
// Paths are record-rooted (SourcePath, ResolveSourceValues). Only explicitly
// mapped text is eligible for text-range annotation. Elements may nest: an
// outer member/object mapping includes its decorations in whole-item actions;
// inner field mappings expose exact source strings. atomic-annotation requires
// annotating the whole referenced unit, even if only its link is displayed.
//
// Consumers must extract markers before Markdown parsing, so markers cannot
// become literal code-fence contents. List layout may indent a mapped string:
// ParseSourceMarkup removes the opening element's line indentation from
// continuation lines when recovering SourceSpan.Text, while preserving that
// layout in the returned marker-free Markdown.

import (
	"fmt"
	"html"
	"regexp"
	"strings"
)

const (
	SourceElement             = "infrapad-source"
	AtomicAnnotationAttribute = "atomic-annotation"
	sourceClose               = "</" + SourceElement + ">"
	sourceOpenPrefix          = "<" + SourceElement + " "
)

var sourceOpenRE = regexp.MustCompile(`^<` + SourceElement + ` path="([^"]*)"( ` + AtomicAnnotationAttribute + `)?>`)

// SourceMarker generates source mapping elements for one path.
type SourceMarker struct {
	Path   SourcePath
	Atomic bool
}

func Source(path SourcePath) SourceMarker { return SourceMarker{Path: path} }

// AtomicSource requires whole-source annotation.
func AtomicSource(path SourcePath) SourceMarker { return SourceMarker{Path: path, Atomic: true} }

// Inline wraps text without adding whitespace or changing its Markdown.
// It can wrap multiline Markdown too; extract markers before Markdown parsing.
func (m SourceMarker) Inline(text string) string {
	open := `<` + SourceElement + ` path="` + html.EscapeString(m.Path.String()) + `"`
	if m.Atomic {
		open += " " + AtomicAnnotationAttribute
	}
	return open + ">" + text + sourceClose
}

// SourceSpan is one extracted source mapping element.
type SourceSpan struct {
	Path   string
	Atomic bool
	// Text excludes markers and enclosing list indentation. Non-atomic
	// leaf elements contain the exact source string; outer elements may
	// additionally include presentation decorations.
	Text     string
	Children []SourceSpan
}

// ParseSourceMarkup extracts source mappings before Markdown parsing, returning
// top-level spans and marker-free text with its original list layout intact.
func ParseSourceMarkup(markup string) ([]SourceSpan, string, error) {
	spans, plain, _, err := parseSpans(markup, 0, false)
	return spans, plain, err
}

func parseSpans(markup string, pos int, nested bool) ([]SourceSpan, string, int, error) {
	var spans []SourceSpan
	var out strings.Builder
	for pos < len(markup) {
		open := strings.Index(markup[pos:], sourceOpenPrefix)
		end := strings.Index(markup[pos:], sourceClose)
		if end >= 0 && (open < 0 || end < open) {
			if !nested {
				return nil, "", 0, fmt.Errorf("unexpected %s", sourceClose)
			}
			out.WriteString(markup[pos : pos+end])
			return spans, out.String(), pos + end + len(sourceClose), nil
		}
		if open < 0 {
			break
		}
		open += pos
		match := sourceOpenRE.FindStringSubmatch(markup[open:])
		if match == nil {
			return nil, "", 0, fmt.Errorf("malformed <%s> element", SourceElement)
		}
		children, text, next, err := parseSpans(markup, open+len(match[0]), true)
		if err != nil {
			return nil, "", 0, err
		}
		prefix := markup[pos:open]
		indent := sourceIndent(markup, open)
		if indent != "" {
			// Wrapping before list indentation makes marker-only edge lines
			// non-empty. Remove their added indentation, not source whitespace.
			if text == "" || strings.HasPrefix(text, "\n") {
				prefix = strings.TrimSuffix(prefix, indent)
			}
			if strings.HasSuffix(text, "\n"+indent) {
				text = strings.TrimSuffix(text, indent)
			}
		}
		out.WriteString(prefix)
		out.WriteString(text)
		source := text
		if indent != "" {
			source = strings.ReplaceAll(source, "\n"+indent, "\n")
		}
		spans = append(spans, SourceSpan{Path: html.UnescapeString(match[1]), Atomic: match[2] != "", Text: source, Children: children})
		pos = next
	}
	if nested {
		return nil, "", 0, fmt.Errorf("unterminated <%s>", SourceElement)
	}
	out.WriteString(markup[pos:])
	return spans, out.String(), len(markup), nil
}

func sourceIndent(markup string, open int) string {
	prefix := markup[strings.LastIndex(markup[:open], "\n")+1 : open]
	if strings.Trim(prefix, " \t") != "" {
		return ""
	}
	return prefix
}

// WithoutSources temporarily removes source metadata at the host output
// boundary until the UI can interpret it. Presenters keep one generation path;
// enabling mappings later requires removing this adapter, not switching renderers.
// The original presentation is not modified.
func (p Presentation) WithoutSources() (Presentation, error) {
	result := Presentation{Cards: make([]Card, len(p.Cards))}
	for n, card := range p.Cards {
		_, markdown, err := ParseSourceMarkup(card.Markdown)
		if err != nil {
			return Presentation{}, err
		}
		card.Markdown = markdown
		card.Fields = append([]Field(nil), card.Fields...)
		for i := range card.Fields {
			_, value, err := ParseSourceMarkup(card.Fields[i].Value)
			if err != nil {
				return Presentation{}, err
			}
			card.Fields[i].Value = value
		}
		result.Cards[n] = card
	}
	return result, nil
}
