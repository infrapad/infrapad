package grpc

import (
	"errors"
	"testing"
	"time"

	"github.com/infrapad/infrapad/server/pkg/content"
	"github.com/infrapad/infrapad/server/pkg/extensions/core"
	"github.com/infrapad/infrapad/server/pkg/extensions/pagerduty"
	"github.com/infrapad/infrapad/server/pkg/model"
)

// Presentation source mappings are sent to the UI in card Markdown and field
// values; the Markdown body has none.
func TestBlockToProtoKeepsPresentationSources(t *testing.T) {
	ct := pagerduty.NewIncidentType(nil, nil)
	text := "Incident details\n\n```\nunclosed fence\n"
	record := content.NewItem(ct, time.Now(), pagerduty.Incident{ID: "I1", URL: "https://pd.example/i/1", Text: text}, nil)
	out, err := blockToProto(model.Block{BlockNumber: 1, Type: ct.Name(), Record: record}, "doc")
	if err != nil {
		t.Fatal(err)
	}
	if out.GetPresentation() == nil {
		t.Fatal("expected presentation, not Markdown fallback")
	}
	card := out.GetPresentation().AsMap()["cards"].([]any)[0].(map[string]any)
	field := card["fields"].([]any)[0].(map[string]any)
	// Canonical-text mappings carry their complete-source fingerprints.
	wantMarkdown := `<infrapad-source path="/content/text" fingerprint="` + content.SourceFingerprint(text) + `">` + text + `</infrapad-source>`
	wantID := `<infrapad-source path="/content/id" fingerprint="` + content.SourceFingerprint("I1") + `">I1</infrapad-source>`
	if card["markdown"] != wantMarkdown || field["value"] != wantID || out.GetMarkdown() != text {
		t.Fatalf("unexpected source mappings in output: %v", out)
	}
}

// failingPresenter is Core/Markdown with a presenter that always fails.
type failingPresenter struct{ *core.MarkdownType }

func (failingPresenter) Present(content.Record) (content.Presentation, error) {
	return content.Presentation{}, errors.New("boom")
}

// A failing presenter falls back to Markdown: the block converts without
// error, with no presentation and the rendered Markdown body.
func TestBlockToProtoPresentationErrorFallsBackToMarkdown(t *testing.T) {
	ct := failingPresenter{core.NewMarkdownType()}
	record := content.NewItem(ct, time.Now(), core.Markdown{Text: "hello"}, nil)
	out, err := blockToProto(model.Block{BlockNumber: 1, Type: ct.Name(), Record: record}, "doc")
	if err != nil {
		t.Fatalf("blockToProto: %v", err)
	}
	if out.GetPresentation() != nil || out.GetMarkdown() != "hello" {
		t.Fatalf("expected markdown fallback, got %v / %q", out.GetPresentation(), out.GetMarkdown())
	}
}
