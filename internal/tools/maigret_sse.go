package tools

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"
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

// Maigret only establishes that a username-like match was observed. It cannot
// establish account ownership, so automated findings always start as Possible.
func maigretConfidenceLabel() string {
	return "POSSIBLE"
}

func writeMaigretConfidenceGuide(out *strings.Builder) {
	fmt.Fprintln(out, "\nEvidence confidence:")
	fmt.Fprintln(out, "- POSSIBLE: username match only; ownership is not established (default for Maigret).")
	fmt.Fprintln(out, "- LIKELY: multiple independent public sources support the same account-owner link.")
	fmt.Fprintln(out, "- CONFIRMED: strong, direct public evidence establishes the link.")
	fmt.Fprintln(out, "- UNVERIFIED: evidence is insufficient, inaccessible, or not independently checked.")
	fmt.Fprintln(out, "Do not promote a result to LIKELY or CONFIRMED based only on matching usernames, display names, avatars, or Maigret output.")
}

func maigretPartialResult(username, reason string, findings []maigretLiveFinding) ToolResult {
	var out strings.Builder
	fmt.Fprintf(&out, "Maigret scan for %q returned partial results.\n", username)
	if reason != "" {
		fmt.Fprintf(&out, "Scan status: %s\n", reason)
	}
	fmt.Fprintln(&out, "\nPotential public profiles observed during the scan:")
	for _, finding := range findings {
		fmt.Fprintf(&out, "- [%s — username match only; identity unverified] %s: %s\n", maigretConfidenceLabel(), finding.Site, finding.URL)
	}
	writeMaigretConfidenceGuide(&out)
	fmt.Fprintf(&out, "\nPartial matches: %d. Each result is a lead, not proof that the account belongs to a particular person.\n", len(findings))
	return ToolResult{
		Output: out.String(),
		Metadata: map[string]any{
			"username": username,
			"profiles_found": len(findings),
			"partial": true,
			"confidence_level": "possible_username_match",
		},
	}
}


// waitMaigretRetry applies a small bounded backoff and stops promptly when the
// parent tool execution is cancelled.
func waitMaigretRetry(ctx context.Context, attempt int) bool {
	delay := time.Duration(attempt+1) * 1500 * time.Millisecond
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
