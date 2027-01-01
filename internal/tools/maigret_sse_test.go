package tools

import (
	"context"
	"strings"
	"testing"
)

func TestAppendMaigretFindingDeduplicatesAndRejectsUnsafeLinks(t *testing.T) {
	var findings []maigretLiveFinding
	seen := make(map[string]bool)
	findings = appendMaigretFinding(findings, seen, "Example", "https://example.com/alice", "maigret.local")
	findings = appendMaigretFinding(findings, seen, "Example duplicate", "https://example.com/alice", "maigret.local")
	findings = appendMaigretFinding(findings, seen, "Internal", "https://maigret.local/results/1", "maigret.local")
	findings = appendMaigretFinding(findings, seen, "Unsafe", "javascript:alert(1)", "maigret.local")
	if len(findings) != 1 {
		t.Fatalf("expected one safe unique finding, got %d", len(findings))
	}
	if findings[0].Site != "Example" || findings[0].URL != "https://example.com/alice" {
		t.Fatalf("unexpected finding: %#v", findings[0])
	}
}

func TestMaigretPartialResultMarksMetadata(t *testing.T) {
	result := maigretPartialResult("alice", "stream interrupted", []maigretLiveFinding{{Site: "Example", URL: "https://example.com/alice"}})
	if result.Error != "" {
		t.Fatalf("unexpected error: %s", result.Error)
	}
	if result.Metadata["partial"] != true {
		t.Fatalf("expected partial metadata, got %#v", result.Metadata)
	}
	if result.Metadata["profiles_found"] != 1 {
		t.Fatalf("expected one profile, got %#v", result.Metadata["profiles_found"])
	}
	if result.Metadata["confidence_level"] != "possible_username_match" {
		t.Fatalf("expected conservative confidence metadata, got %#v", result.Metadata["confidence_level"])
	}
	if !strings.Contains(result.Output, "[POSSIBLE — username match only; identity unverified]") {
		t.Fatalf("expected each result to be marked POSSIBLE, got: %s", result.Output)
	}
	if !strings.Contains(result.Output, "Do not promote a result to LIKELY or CONFIRMED") {
		t.Fatalf("expected evidence promotion guardrail, got: %s", result.Output)
	}
}

func TestMaigretConfidenceGuideDefinesEvidenceLevels(t *testing.T) {
	var out strings.Builder
	writeMaigretConfidenceGuide(&out)
	for _, level := range []string{"POSSIBLE", "LIKELY", "CONFIRMED", "UNVERIFIED"} {
		if !strings.Contains(out.String(), level) {
			t.Fatalf("confidence guide missing %s", level)
		}
	}
}

func TestWaitMaigretRetryStopsWhenContextIsCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if waitMaigretRetry(ctx, 0) {
		t.Fatal("expected retry wait to stop for a cancelled context")
	}
}
