package memory

import (
	"fmt"
	"sort"
	"strings"
	"unicode"
)

// GraphContext builds a small, deterministic knowledge graph from saved memory
// metadata. It deliberately labels edges as tags/co-occurrence rather than
// inventing semantic relationships that were never stored.
func (m *Manager) GraphContext(query string, maxEntries int) string {
	if maxEntries <= 0 {
		maxEntries = 5
	}
	terms := graphTokens(query)
	if len(terms) == 0 {
		return ""
	}

	entries := m.Entries()
	type scored struct {
		entry Entry
		score int
		tags  []string
	}
	var matches []scored
	for _, entry := range entries {
		haystack := strings.ToLower(entry.Title + " " + entry.Content)
		score := 0
		for _, term := range terms {
			if strings.Contains(haystack, term) {
				score++
			}
		}
		if score == 0 {
			continue
		}
		matches = append(matches, scored{entry: entry, score: score, tags: graphMetadata(entry.Content)})
	}
	if len(matches) == 0 {
		return ""
	}
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].score == matches[j].score {
			return matches[i].entry.ModTime.After(matches[j].entry.ModTime)
		}
		return matches[i].score > matches[j].score
	})
	if len(matches) > maxEntries {
		matches = matches[:maxEntries]
	}

	var b strings.Builder
	b.WriteString("\n\n## Memory Knowledge Graph\n")
	b.WriteString("This lightweight graph is derived from explicitly saved memory titles, categories and tags. A shared-tag edge indicates co-classification, not proof of a real-world relationship.\n")
	for _, match := range matches {
		fmt.Fprintf(&b, "- [memory] %s", match.entry.Title)
		if len(match.tags) > 0 {
			fmt.Fprintf(&b, " -- tagged_with --> %s", strings.Join(match.tags, ", "))
		}
		b.WriteByte('\n')
	}
	// Show shared-tag links only when two distinct saved memories carry the tag.
	links := 0
	for i := 0; i < len(matches) && links < 8; i++ {
		for j := i + 1; j < len(matches) && links < 8; j++ {
			for _, a := range matches[i].tags {
				for _, c := range matches[j].tags {
					if strings.EqualFold(a, c) {
						fmt.Fprintf(&b, "- [shared-tag:%s] %s <-> %s\n", a, matches[i].entry.Title, matches[j].entry.Title)
						links++
						break
					}
				}
				if links >= 8 {
					break
				}
			}
		}
	}
	return b.String()
}

func graphMetadata(content string) []string {
	var tags []string
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		lower := strings.ToLower(line)
		var raw string
		switch {
		case strings.HasPrefix(lower, "category:"):
			raw = strings.TrimSpace(line[len("category:"):])
		case strings.HasPrefix(lower, "tags:"):
			raw = strings.TrimSpace(line[len("tags:"):])
		}
		if raw == "" {
			continue
		}
		for _, part := range strings.Split(raw, ",") {
			part = strings.TrimSpace(part)
			if part != "" {
				tags = append(tags, part)
			}
		}
	}
	return tags
}

func graphTokens(text string) []string {
	seen := make(map[string]bool)
	var tokens []string
	var word strings.Builder
	flush := func() {
		value := strings.ToLower(word.String())
		if len([]rune(value)) >= 2 && !seen[value] {
			seen[value] = true
			tokens = append(tokens, value)
		}
		word.Reset()
	}
	for _, r := range text {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			word.WriteRune(r)
		} else if word.Len() > 0 {
			flush()
		}
	}
	if word.Len() > 0 {
		flush()
	}
	return tokens
}
