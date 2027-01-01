package tools

import "testing"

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
	if result.Output == "" {
		t.Fatal("expected a user-facing partial result")
	}
}
