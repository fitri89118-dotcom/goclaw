package llm

import (
	"context"
	"fmt"
	"log/slog"
)

// FallbackProvider retries another configured model only when a provider fails
// before it has produced user-visible text or a tool call. It never switches
// providers after partial output, which would duplicate or corrupt a reply.
type FallbackProvider struct {
	primaryModel string
	fallbacks    []string
	providers    map[string]LLMProvider
}

func NewFallbackProvider(primaryModel string, fallbacks []string, providers map[string]LLMProvider) *FallbackProvider {
	return &FallbackProvider{
		primaryModel: primaryModel,
		fallbacks:    append([]string(nil), fallbacks...),
		providers:    providers,
	}
}

func (p *FallbackProvider) Models() []ModelInfo {
	var models []ModelInfo
	for _, candidate := range append([]string{p.primaryModel}, p.fallbacks...) {
		providerName, modelName := ParseProviderModel(candidate)
		if provider, ok := p.providers[providerName]; ok {
			for _, info := range provider.Models() {
				if info.ID == modelName {
					models = append(models, info)
				}
			}
			if len(models) == 0 {
				models = append(models, ModelInfo{ID: modelName, Name: candidate, Provider: providerName})
			}
		}
	}
	return models
}

func (p *FallbackProvider) ChatStream(ctx context.Context, req ChatRequest) (<-chan ChatEvent, error) {
	candidates := append([]string{p.primaryModel}, p.fallbacks...)
	out := make(chan ChatEvent, 100)

	go func() {
		defer close(out)
		var lastErr error

		for index, candidate := range candidates {
			providerName, modelName := ParseProviderModel(candidate)
			provider, ok := p.providers[providerName]
			if !ok || provider == nil {
				lastErr = fmt.Errorf("provider %q is not configured", providerName)
				continue
			}

			attempt := req
			attempt.Model = modelName
			stream, err := provider.ChatStream(ctx, attempt)
			if err != nil {
				lastErr = err
				slog.Warn("LLM provider failed; trying fallback", "provider", providerName, "model", modelName, "attempt", index+1, "error", err)
				continue
			}

			producedOutput := false
			retry := false
			for event := range stream {
				if event.Type == EventError {
					lastErr = event.Error
					if !producedOutput {
						retry = true
						slog.Warn("LLM stream failed before output; trying fallback", "provider", providerName, "model", modelName, "attempt", index+1, "error", event.Error)
						break
					}
					out <- event
					return
				}
				if event.Type == EventTextDelta || event.Type == EventToolCallStart || event.Type == EventToolCallDone {
					producedOutput = true
				}
				out <- event
			}

			if retry {
				continue
			}
			if lastErr == nil || producedOutput {
				return
			}
		}

		if lastErr == nil {
			lastErr = fmt.Errorf("all configured LLM providers are unavailable")
		}
		out <- ChatEvent{Type: EventError, Error: fmt.Errorf("all LLM providers failed: %w", lastErr)}
	}()

	return out, nil
}
