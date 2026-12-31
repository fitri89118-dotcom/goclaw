package llm

import (
	"context"
	"fmt"
	"log/slog"
)

// FallbackProvider retries another configured model only when a provider fails
// before it has produced user-visible text or a tool call.
type FallbackProvider struct {
	primaryModel    string
	primaryProvider LLMProvider
	fallbacks       []string
	providers       map[string]LLMProvider
}

func NewFallbackProvider(primaryModel string, primaryProvider LLMProvider, fallbacks []string, providers map[string]LLMProvider) *FallbackProvider {
	return &FallbackProvider{
		primaryModel: primaryModel,
		primaryProvider: primaryProvider,
		fallbacks: append([]string(nil), fallbacks...),
		providers: providers,
	}
}

func (p *FallbackProvider) Models() []ModelInfo {
	models := append([]ModelInfo(nil), p.primaryProvider.Models()...)
	for _, candidate := range p.fallbacks {
		providerName, modelName := ParseProviderModel(candidate)
		if provider, ok := p.providers[providerName]; ok && provider != nil {
			found := false
			for _, info := range provider.Models() {
				if info.ID == modelName {
					models = append(models, info)
					found = true
				}
			}
			if !found {
				models = append(models, ModelInfo{ID: modelName, Name: candidate, Provider: providerName})
			}
		}
	}
	return models
}

func (p *FallbackProvider) ChatStream(ctx context.Context, req ChatRequest) (<-chan ChatEvent, error) {
	type candidate struct {
		name string
		model string
		provider LLMProvider
	}
	primaryName, primaryModel := ParseProviderModel(p.primaryModel)
	candidates := []candidate{{name: primaryName, model: primaryModel, provider: p.primaryProvider}}
	for _, name := range p.fallbacks {
		providerName, modelName := ParseProviderModel(name)
		if provider, ok := p.providers[providerName]; ok && provider != nil {
			candidates = append(candidates, candidate{name: providerName, model: modelName, provider: provider})
		}
	}

	out := make(chan ChatEvent, 100)
	go func() {
		defer close(out)
		var lastErr error
		for index, item := range candidates {
			attempt := req
			attempt.Model = item.model
			stream, err := item.provider.ChatStream(ctx, attempt)
			if err != nil {
				lastErr = err
				slog.Warn("LLM provider failed; trying fallback", "provider", item.name, "model", item.model, "attempt", index+1, "error", err)
				continue
			}

			producedOutput := false
			retry := false
			for event := range stream {
				if event.Type == EventError {
					lastErr = event.Error
					if !producedOutput {
						retry = true
						slog.Warn("LLM stream failed before output; trying fallback", "provider", item.name, "model", item.model, "attempt", index+1, "error", event.Error)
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
			// A cleanly closed stream is a successful attempt, even if it emitted no text.
			return
		}
		if lastErr == nil {
			lastErr = fmt.Errorf("no configured fallback provider is available")
		}
		out <- ChatEvent{Type: EventError, Error: fmt.Errorf("all LLM providers failed: %w", lastErr)}
	}()
	return out, nil
}
