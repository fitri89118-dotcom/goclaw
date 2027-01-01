package tools

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
)

type MaigretTool struct {
	BaseURL  string
	Password string
	Client   *http.Client
}

type maigretInput struct {
	Username string `json:"username"`
}

var (
	maigretCSRFPattern = regexp.MustCompile(`(?i)name=["']csrf_token["']\s+value=["']([^"']+)["']`)
	maigretProfileLink = regexp.MustCompile(`(?i)<a[^>]+href=["']([^"']+)["'][^>]*target=["']_blank["'][^>]*>([^<]+)</a>`)
	maigretUsernamePattern = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_.-]{0,63}$`)
)

func NewMaigretTool() *MaigretTool {
	jar, _ := cookiejar.New(nil)
	return &MaigretTool{
		BaseURL: strings.TrimRight(strings.TrimSpace(os.Getenv("MAIGRET_URL")), "/"),
		Password: os.Getenv("MAIGRET_WEB_PASSWORD"),
		Client: &http.Client{Jar: jar, Timeout: 5 * time.Minute},
	}
}

func (t *MaigretTool) Name() string { return "maigret_username_search" }

func (t *MaigretTool) Description() string {
	return "Search a user-provided username across public websites using the configured Maigret OSINT service. Only search usernames supplied for legitimate, authorized research or self-audits. Do not use this to identify, locate, profile, or compile sensitive personal information about a private person. Results are leads, not proof that accounts belong to the same person; verify each source independently."
}

func (t *MaigretTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"username":{"type":"string","description":"A public username/handle to check across public websites. Do not enter a person's real name, email, phone number, address, or other sensitive personal data."}},"required":["username"]}`)
}

func (t *MaigretTool) Execute(ctx context.Context, raw json.RawMessage) (ToolResult, error) {
	var in maigretInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return ToolResult{Error: "invalid input: " + err.Error()}, nil
	}
	username := strings.TrimSpace(in.Username)
	if !maigretUsernamePattern.MatchString(username) || username == "." || username == ".." {
		return ToolResult{Error: "username must be 1-64 characters using letters, numbers, dot, underscore, or hyphen; real names and personal contact details are not accepted"}, nil
	}
	if t.BaseURL == "" {
		return ToolResult{Error: "Maigret is not connected. Set MAIGRET_URL to the URL of your existing Maigret web service in Render."}, nil
	}
	if t.Client == nil {
		return ToolResult{Error: "Maigret HTTP client is not initialized"}, nil
	}

	ctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	base, err := url.Parse(t.BaseURL)
	if err != nil || (base.Scheme != "https" && base.Scheme != "http") || base.Host == "" {
		return ToolResult{Error: "MAIGRET_URL must be a valid HTTP(S) URL"}, nil
	}

	get := func(path string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(t.BaseURL, "/")+path, nil)
		if err != nil { return nil, err }
		if t.Password != "" { req.SetBasicAuth("", t.Password) }
		req.Header.Set("User-Agent", "GoClaw-Maigret-Bridge/1.0")
		return t.Client.Do(req)
	}
	resp, err := get("/")
	if err != nil { return ToolResult{Error: "cannot reach Maigret: " + err.Error()}, nil }
	home, readErr := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	resp.Body.Close()
	if readErr != nil { return ToolResult{Error: "cannot read Maigret page: " + readErr.Error()}, nil }
	if resp.StatusCode != http.StatusOK { return ToolResult{Error: fmt.Sprintf("Maigret homepage returned HTTP %d; check service URL/password", resp.StatusCode)}, nil }
	match := maigretCSRFPattern.FindSubmatch(home)
	if len(match) != 2 { return ToolResult{Error: "could not find Maigret CSRF token; the deployed Maigret version may have changed its web interface"}, nil }

	form := url.Values{}
	form.Set("usernames", username)
	form.Set("csrf_token", string(match[1]))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.BaseURL+"/api/scan", strings.NewReader(form.Encode()))
	if err != nil { return ToolResult{Error: err.Error()}, nil }
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "GoClaw-Maigret-Bridge/1.0")
	if t.Password != "" { req.SetBasicAuth("", t.Password) }
	resp, err = t.Client.Do(req)
	if err != nil { return ToolResult{Error: "could not start Maigret scan: " + err.Error()}, nil }
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	resp.Body.Close()
	if readErr != nil { return ToolResult{Error: "could not read Maigret scan response: " + readErr.Error()}, nil }
	if resp.StatusCode != http.StatusOK { return ToolResult{Error: fmt.Sprintf("Maigret scan start returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))}, nil }
	var started struct { JobID string `json:"job_id"`; Error string `json:"error"` }
	if err := json.Unmarshal(body, &started); err != nil || started.JobID == "" {
		return ToolResult{Error: "Maigret returned an unexpected scan response: " + strings.TrimSpace(string(body))}, nil
	}

	redirectPath := ""
	scanError := ""
	sseType := ""
	streamFailure := ""
	var liveFindings []maigretLiveFinding
	seenFindings := make(map[string]bool)

	// The Maigret worker can outlive an individual SSE connection. Reconnect a
	// small number of times after EOF/network errors; deduplication prevents
	// replayed events from appearing twice. A restarted Maigret process may
	// still lose its in-memory job, in which case we preserve collected leads.
	for reconnect := 0; reconnect <= 2 && redirectPath == "" && scanError == ""; reconnect++ {
		streamResp, streamErr := get("/api/scan/"+url.PathEscape(started.JobID)+"/stream")
		if streamErr != nil {
			streamFailure = streamErr.Error()
			if reconnect < 2 && waitMaigretRetry(ctx, reconnect) { continue }
			break
		}
		if streamResp.StatusCode != http.StatusOK {
			status := streamResp.StatusCode
			io.Copy(io.Discard, io.LimitReader(streamResp.Body, 64*1024))
			streamResp.Body.Close()
			streamFailure = fmt.Sprintf("Maigret progress stream returned HTTP %d", status)
			if status >= 500 && reconnect < 2 && waitMaigretRetry(ctx, reconnect) { continue }
			break
		}

		scanner := bufio.NewScanner(io.LimitReader(streamResp.Body, 2*1024*1024))
		scanner.Buffer(make([]byte, 4096), 1024*1024)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if strings.HasPrefix(line, "event:") {
				sseType = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
				continue
			}
			if line == "" || strings.HasPrefix(line, ":") || !strings.HasPrefix(line, "data:") {
				continue // ignore SSE comments and keep-alive frames
			}
			var event struct {
				Type string `json:"type"`
				Status string `json:"status"`
				Redirect string `json:"redirect"`
				URL string `json:"url"`
				ResultsURL string `json:"results_url"`
				Message string `json:"message"`
				Error string `json:"error"`
				Site string `json:"site"`
			}
			if err := json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(line, "data:"))), &event); err != nil {
				sseType = ""
				continue
			}
			eventType := strings.ToLower(strings.TrimSpace(event.Type))
			if eventType == "" { eventType = strings.ToLower(strings.TrimSpace(event.Status)) }
			if eventType == "" { eventType = strings.ToLower(sseType) }
			if eventType == "found" || eventType == "result" {
				liveFindings = appendMaigretFinding(liveFindings, seenFindings, event.Site, event.URL, base.Host)
			}
			if eventType == "error" || event.Error != "" {
				scanError = event.Message
				if scanError == "" { scanError = event.Error }
			}
			if redirectPath == "" {
				redirectPath = event.Redirect
				if redirectPath == "" { redirectPath = event.ResultsURL }
				if redirectPath == "" && (eventType == "done" || eventType == "complete" || eventType == "completed" || eventType == "finished" || eventType == "success") {
					redirectPath = event.URL
				}
			}
			sseType = ""
			if redirectPath != "" { break }
		}
		scanErr := scanner.Err()
		streamResp.Body.Close()
		if scanErr != nil { streamFailure = scanErr.Error() } else { streamFailure = "Maigret progress stream closed before a completion event" }
		if redirectPath == "" && scanError == "" && reconnect < 2 {
			if waitMaigretRetry(ctx, reconnect) { continue }
		}
		break
	}
	if redirectPath == "" {
		reason := scanError
		if reason == "" && streamFailure != "" { reason = "progress stream interrupted: " + streamFailure }
		if reason == "" { reason = "the service ended the scan without generating a report page" }
		if len(liveFindings) > 0 { return maigretPartialResult(username, reason, liveFindings), nil }
		if scanError != "" { return ToolResult{Error: "Maigret scan failed: " + scanError}, nil }
		if streamFailure != "" { return ToolResult{Error: "Maigret progress stream failed: " + streamFailure}, nil }
		return ToolResult{Error: "Maigret scan ended without a results page or streamed profile findings. The service may have timed out, restarted, or changed its web interface."}, nil
	}
	resultURL, err := base.Parse(redirectPath)
	if err != nil { return ToolResult{Error: "Maigret returned an invalid results link"}, nil }
	// The worker may emit its terminal redirect just before the report is
	// fully written. Retry transient network failures, 404s, and 5xx responses
	// briefly before falling back to the already collected live findings.
	var resultResp *http.Response
	var reportErr error
	var reportStatus int
	for attempt := 0; attempt < 4; attempt++ {
		resultResp, reportErr = get(resultURL.RequestURI())
		if reportErr == nil {
			reportStatus = resultResp.StatusCode
			if reportStatus == http.StatusOK { break }
			io.Copy(io.Discard, io.LimitReader(resultResp.Body, 64*1024))
			resultResp.Body.Close()
			if reportStatus != http.StatusNotFound && reportStatus < 500 { break }
		}
		if attempt < 3 && !waitMaigretRetry(ctx, attempt) { break }
	}
	if reportErr != nil {
		if len(liveFindings) > 0 { return maigretPartialResult(username, "report page unavailable after retries: "+reportErr.Error(), liveFindings), nil }
		return ToolResult{Error: "scan completed but results page could not be loaded after retries: " + reportErr.Error()}, nil
	}
	if reportStatus != http.StatusOK {
		if len(liveFindings) > 0 { return maigretPartialResult(username, fmt.Sprintf("report page remained unavailable after retries (HTTP %d)", reportStatus), liveFindings), nil }
		return ToolResult{Error: fmt.Sprintf("scan completed but results page remained unavailable after retries (HTTP %d)", reportStatus)}, nil
	}
	resultHTML, readErr := io.ReadAll(io.LimitReader(resultResp.Body, 2*1024*1024))
	resultResp.Body.Close()
	if readErr != nil {
		if len(liveFindings) > 0 { return maigretPartialResult(username, "report page read failed: "+readErr.Error(), liveFindings), nil }
		return ToolResult{Error: "scan completed but results could not be read: " + readErr.Error()}, nil
	}

	var out strings.Builder
	fmt.Fprintf(&out, "Maigret username scan completed for %q.\n\n", username)
	fmt.Fprintf(&out, "Full report: %s%s\n", t.BaseURL, redirectPath)
	fmt.Fprintln(&out, "Potential public profiles found:")
	count := 0
	for _, link := range maigretProfileLink.FindAllSubmatch(resultHTML, -1) {
		if len(link) != 3 { continue }
		href := html.UnescapeString(string(link[1]))
		label := strings.TrimSpace(html.UnescapeString(string(link[2])))
		parsed, parseErr := url.Parse(href)
		if parseErr != nil || parsed.Host == "" || parsed.Host == base.Host || label == "" { continue }
		if strings.Contains(strings.ToLower(label), "report") || strings.Contains(strings.ToLower(label), "graph") { continue }
		fmt.Fprintf(&out, "- [%s — username match only; identity unverified] %s: %s\n", maigretConfidenceLabel(), label, href)
		count++
		if count >= 50 { break }
	}
	if count == 0 { fmt.Fprintln(&out, "- No profile links were extracted from the report page. Open the full report to inspect results.") }
	writeMaigretConfidenceGuide(&out)
	fmt.Fprintf(&out, "\nPotential matches: %d. Maigret findings remain POSSIBLE until independently corroborated.\n", count)
	return ToolResult{Output: out.String(), Metadata: map[string]any{"username": username, "profiles_found": count, "report_url": t.BaseURL + redirectPath, "confidence_level": "possible_username_match"}}, nil
}
