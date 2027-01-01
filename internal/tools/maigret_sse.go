package tools

import (
	"fmt"
	"net/url"
	"strings"
)

type maigretLiveFinding struct {
	Site string
	URL  string
}

func appendMaigretFinding(findings []maigretLiveFinding, seen map[string]bool, site, rawURL string, baseHost string) []maigretLiveFinding {
	site = strings.TrimSpace(site)
	rawURL = strings.TrimSpace(rawURL)
	parsed, err := url.Parse(rawURL)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" || strings.EqualFold(parsed.Host, baseHost) {
		return findings
	}
	key := strings.ToLower(parsed.String())
	if seen[key] {
		return findings
	}
	seen[key] = true
	if site == "" {
		site = parsed.Host
	}
	return append(findings, maigretLiveFinding{Site: site, URL: parsed.String()})
}

func maigretPartialResult(username, reason string, findings []maigretLiveFinding) ToolResult {
	var out strings.Builder
	fmt.Fprintf(&out, "Maigret scan for %q returned partial results.\n", username)
	if reason != "" {
		fmt.Fprintf(&out, "Scan status: %s\n", reason)
	}
	fmt.Fprintln(&out, "\nPotential public profiles observed during the scan:")
	for _, finding := range findings {
		fmt.Fprintf(&out, "- %s: %s\n", finding.Site, finding.URL)
	}
	fmt.Fprintf(&out, "\nPartial matches: %d. A username match is not identity verification; accounts may belong to different people. Confirm each result using independent public evidence.\n", len(findings))
	return ToolResult{
		Output: out.String(),
		Metadata: map[string]any{
			"username": username,
			"profiles_found": len(findings),
			"partial": true,
		},
	}
}
