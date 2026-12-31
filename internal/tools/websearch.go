package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const searchTimeout = 24 * time.Second
const searchProviderTimeout = 10 * time.Second

// WebSearchTool searches the web and returns results.
// Uses DuckDuckGo's HTML search (no API key required).
type WebSearchTool struct{}

type webSearchInput struct {
	Query      string `json:"query"`
	MaxResults int    `json:"max_results,omitempty"`
}

func (t *WebSearchTool) Name() string { return "web_search" }

func (t *WebSearchTool) Description() string {
	return "Search the web for information. Returns search results with titles, URLs, and snippets. Use this when you need current information, documentation, or to find web resources."
}

func (t *WebSearchTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"query": {
				"type": "string",
				"description": "The search query"
			},
			"max_results": {
				"type": "integer",
				"description": "Maximum number of results to return (default: 5, max: 10)"
			}
		},
		"required": ["query"]
	}`)
}

func (t *WebSearchTool) Execute(ctx context.Context, input json.RawMessage) (ToolResult, error) {
	var in webSearchInput
	if err := json.Unmarshal(input, &in); err != nil {
		return ToolResult{Error: fmt.Sprintf("invalid input: %v", err)}, nil
	}

	if in.Query == "" {
		return ToolResult{Error: "query is required"}, nil
	}

	maxResults := in.MaxResults
	if maxResults <= 0 {
		maxResults = 5
	}
	if maxResults > 10 {
		maxResults = 10
	}

	ctx, cancel := context.WithTimeout(ctx, searchTimeout)
	defer cancel()

	results, err := duckDuckGoSearch(ctx, in.Query, maxResults)
	if err != nil {
		return ToolResult{Error: fmt.Sprintf("search failed: %v", err)}, nil
	}

	if len(results) == 0 {
		return ToolResult{Output: "No results found for: " + in.Query}, nil
	}

	var sb strings.Builder
	for i, r := range results {
		fmt.Fprintf(&sb, "%d. **%s**\n   %s\n   %s\n\n", i+1, r.Title, r.URL, r.Snippet)
	}

	return ToolResult{
		Output: sb.String(),
		Metadata: map[string]any{
			"query":       in.Query,
			"num_results": len(results),
		},
	}, nil
}

type searchResult struct {
	Title   string
	URL     string
	Snippet string
}

// duckDuckGoSearch tries independent public HTML search providers.
// It deliberately avoids browser automation and API keys to stay lightweight.
func duckDuckGoSearch(ctx context.Context, query string, maxResults int) ([]searchResult, error) {
	providers := []struct {
		name string
		url  string
		parse func(string, int) []searchResult
	}{
		{"DuckDuckGo", "https://html.duckduckgo.com/html/?q=" + url.QueryEscape(query), parseDDGResults},
		{"Bing", "https://www.bing.com/search?q=" + url.QueryEscape(query), parseBingResults},
	}
	var failures []string
	for _, provider := range providers {
		providerCtx, cancel := context.WithTimeout(ctx, searchProviderTimeout)
		req, err := http.NewRequestWithContext(providerCtx, http.MethodGet, provider.url, nil)
		if err != nil {
			cancel()
			failures = append(failures, provider.name+": "+err.Error())
			continue
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; GoClaw/1.0; +https://github.com/sausheong/goclaw)")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			cancel()
			failures = append(failures, provider.name+": "+err.Error())
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
		resp.Body.Close()
		cancel()
		if readErr != nil {
			failures = append(failures, provider.name+": "+readErr.Error())
			continue
		}
		if resp.StatusCode != http.StatusOK {
			failures = append(failures, fmt.Sprintf("%s: HTTP %d", provider.name, resp.StatusCode))
			continue
		}
		results := provider.parse(string(body), maxResults)
		if len(results) > 0 {
			return results, nil
		}
		failures = append(failures, provider.name+": no parseable results")
	}
	return nil, fmt.Errorf("all search providers failed: %s", strings.Join(failures, "; "))
}

// parseBingResults extracts organic results from Bing's lightweight HTML markup.
func parseBingResults(html string, maxResults int) []searchResult {
	var results []searchResult
	remaining := html
	for len(results) < maxResults {
		idx := strings.Index(remaining, `class="b_algo"`)
		if idx < 0 { break }
		remaining = remaining[idx:]
		end := strings.Index(remaining, `</li>`)
		if end < 0 { break }
		item := remaining[:end]
		h2 := strings.Index(item, "<h2")
		if h2 >= 0 { item = item[h2:] }
		href := extractAttr(item, "href")
		title := extractTagText(item, "a")
		snippet := ""
		if p := strings.Index(item, "<p"); p >= 0 { snippet = extractTagText(item[p:], "p") }
		parsed, err := url.Parse(href)
		if err == nil && parsed != nil && (parsed.Scheme == "https" || parsed.Scheme == "http") && title != "" {
			results = append(results, searchResult{Title: cleanHTMLText(title), URL: href, Snippet: cleanHTMLText(snippet)})
		}
		remaining = remaining[end+5:]
	}
	return results
}

// parseDDGResults extracts search results from DuckDuckGo's HTML response.
func parseDDGResults(html string, maxResults int) []searchResult {
	var results []searchResult

	// DuckDuckGo HTML results are in <a class="result__a" ...> tags
	// with snippets in <a class="result__snippet" ...> tags
	remaining := html
	for len(results) < maxResults {
		// Find result link
		linkIdx := strings.Index(remaining, `class="result__a"`)
		if linkIdx == -1 {
			break
		}
		remaining = remaining[linkIdx:]

		// Extract href
		href := extractAttr(remaining, "href")
		// Extract title text
		title := extractTagText(remaining, "a")

		// Find snippet
		snippetIdx := strings.Index(remaining, `class="result__snippet"`)
		snippet := ""
		if snippetIdx != -1 {
			snippet = extractTagText(remaining[snippetIdx:], "a")
		}

		// Clean up the URL — DDG wraps URLs in a redirect
		cleanURL := cleanDDGURL(href)

		if cleanURL != "" && title != "" {
			results = append(results, searchResult{
				Title:   cleanHTMLText(title),
				URL:     cleanURL,
				Snippet: cleanHTMLText(snippet),
			})
		}

		// Move past this result
		nextIdx := strings.Index(remaining[1:], `class="result__a"`)
		if nextIdx == -1 {
			break
		}
		remaining = remaining[nextIdx+1:]
	}

	return results
}

// extractAttr extracts the value of the first href attribute found.
func extractAttr(html, attr string) string {
	needle := attr + `="`
	idx := strings.Index(html, needle)
	if idx == -1 {
		return ""
	}
	start := idx + len(needle)
	end := strings.Index(html[start:], `"`)
	if end == -1 {
		return ""
	}
	return html[start : start+end]
}

// extractTagText extracts text content from the first occurrence of a tag.
func extractTagText(html, tag string) string {
	start := strings.Index(html, ">")
	if start == -1 {
		return ""
	}
	start++
	endTag := "</" + tag + ">"
	end := strings.Index(html[start:], endTag)
	if end == -1 {
		return ""
	}
	return html[start : start+end]
}

// cleanDDGURL extracts the actual URL from DuckDuckGo's redirect wrapper.
func cleanDDGURL(rawURL string) string {
	// DDG wraps URLs like: //duckduckgo.com/l/?uddg=https%3A%2F%2Fexample.com&rut=...
	if strings.Contains(rawURL, "uddg=") {
		parsed, err := url.Parse(rawURL)
		if err != nil {
			return rawURL
		}
		uddg := parsed.Query().Get("uddg")
		if uddg != "" {
			return uddg
		}
	}
	if strings.HasPrefix(rawURL, "//") {
		return "https:" + rawURL
	}
	return rawURL
}

// cleanHTMLText removes HTML tags and decodes common entities.
func cleanHTMLText(s string) string {
	// Strip HTML tags
	var out strings.Builder
	inTag := false
	for _, r := range s {
		if r == '<' {
			inTag = true
			continue
		}
		if r == '>' {
			inTag = false
			continue
		}
		if !inTag {
			out.WriteRune(r)
		}
	}
	result := out.String()
	result = strings.ReplaceAll(result, "&amp;", "&")
	result = strings.ReplaceAll(result, "&lt;", "<")
	result = strings.ReplaceAll(result, "&gt;", ">")
	result = strings.ReplaceAll(result, "&quot;", `"`)
	result = strings.ReplaceAll(result, "&#x27;", "'")
	result = strings.ReplaceAll(result, "&nbsp;", " ")
	return strings.TrimSpace(result)
}
