package main

import (
	"context"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/modelcatalog"
	"github.com/luispabon/steiner/internal/tui"
)

func TestModelEntriesFromChoices(t *testing.T) {
	got := modelEntriesFromChoices([]modelcatalog.ModelChoice{{
		Ref:              "openai/gpt-5",
		Display:          "GPT 5",
		SupportedEfforts: []string{"low", "high"},
		Current:          true,
	}})
	want := []tui.ModelEntry{{
		Ref:              "openai/gpt-5",
		Display:          "GPT 5",
		SupportedEfforts: []string{"low", "high"},
		Current:          true,
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("modelEntriesFromChoices() = %#v, want %#v", got, want)
	}
}

func TestModelEntriesFromChoicesIncludesConfigOnlyChoicesWhenDiscoveryDisabled(t *testing.T) {
	cfg := config.Config{
		Models: config.ModelsConfig{
			Effective: config.EffectiveModelAssignments{
				DefaultModel:            "local",
				ActiveOrchestratorModel: "local",
			},
			Definitions: map[string]config.ModelConfig{
				"local": {
					Provider: "ollama",
					ID:       "qwen",
					Advanced: config.AdvancedConfig{Reasoning: config.ReasoningConfig{SupportedEfforts: []string{"low"}}},
				},
			},
		},
		Providers: map[string]config.ProviderConfig{"ollama": {Type: config.ProviderTypeOllama}},
	}
	service := modelcatalog.NewService(nil, modelcatalog.NewCache(t.TempDir()), modelcatalog.NewStore(t.TempDir()+"/popularity.json"), nil, false)
	entries := modelEntriesFromChoices(service.Choices(&cfg, "local"))
	if len(entries) != 1 || entries[0].Ref != "local" || !entries[0].Current || !reflect.DeepEqual(entries[0].SupportedEfforts, []string{"low"}) {
		t.Fatalf("config-only entries = %#v", entries)
	}
}

type catalogTestEnumerator struct {
	wait time.Duration
}

func (e catalogTestEnumerator) Enumerate(ctx context.Context, ep modelcatalog.Endpoint, _ modelcatalog.EnumerationOptions) (modelcatalog.EnumerationResult, error) {
	wait := e.wait
	if ep.Alias == "slow" {
		wait = 40 * time.Millisecond
	}
	select {
	case <-time.After(wait):
	case <-ctx.Done():
		return modelcatalog.EnumerationResult{}, ctx.Err()
	}
	return modelcatalog.EnumerationResult{Models: []modelcatalog.DiscoveredModel{{
		ProviderAlias: ep.Alias,
		ID:            ep.Alias + "-discovered",
		DisplayName:   ep.Alias,
	}}}, nil
}

func TestModelCatalogRefreshPublishesAndCloses(t *testing.T) {
	cache := modelcatalog.NewCache(t.TempDir())
	service := modelcatalog.NewService(func(_ string, _ *http.Client) (modelcatalog.Enumerator, error) {
		return catalogTestEnumerator{}, nil
	}, cache, modelcatalog.NewStore(t.TempDir()+"/popularity.json"), &http.Client{}, true)
	cfg := config.Config{
		Models: config.ModelsConfig{Effective: config.EffectiveModelAssignments{
			DefaultModel:            "fast",
			ActiveOrchestratorModel: "fast",
		}, Definitions: map[string]config.ModelConfig{
			"fast": {Provider: "fast", ID: "fast-model"},
		}},
		Providers: map[string]config.ProviderConfig{
			"fast": {Type: config.ProviderTypeOpenAI, BaseURL: "http://fast"},
			"slow": {Type: config.ProviderTypeOpenAI, BaseURL: "http://slow"},
		},
	}
	sess, err := interactive.NewSession(interactive.Dependencies{Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	updates := make(chan []tui.ModelEntry, 2)
	startModelCatalogRefresh(context.Background(), cliRuntime{
		cfg:          cfg,
		modelCatalog: service,
		modelCatalogEndpoints: []modelcatalog.Endpoint{
			{Alias: "fast", Type: "openai", BaseURL: "http://fast"},
			{Alias: "slow", Type: "openai", BaseURL: "http://slow"},
		},
	}, sess, updates)
	first := <-updates
	foundFast := false
	for _, entry := range first {
		if entry.Ref == "fast/fast-discovered" {
			foundFast = true
		}
	}
	if !foundFast {
		t.Fatalf("first refresh batch = %#v, want fast provider completion", first)
	}
	batches := 1
	for range updates {
		batches++
	}
	if batches != 2 {
		t.Fatalf("refresh batches = %d, want two", batches)
	}
}

func TestModelCatalogRefreshCancelDoesNotBlock(t *testing.T) {
	cache := modelcatalog.NewCache(t.TempDir())
	service := modelcatalog.NewService(func(_ string, _ *http.Client) (modelcatalog.Enumerator, error) {
		return catalogTestEnumerator{wait: 50 * time.Millisecond}, nil
	}, cache, modelcatalog.NewStore(t.TempDir()+"/popularity.json"), &http.Client{}, true)
	cfg := config.Config{Models: config.ModelsConfig{Effective: config.EffectiveModelAssignments{
		DefaultModel:            "slow",
		ActiveOrchestratorModel: "slow",
	}}}
	sess, err := interactive.NewSession(interactive.Dependencies{Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	updates := make(chan []tui.ModelEntry)
	done := make(chan struct{})
	go func() {
		startModelCatalogRefresh(ctx, cliRuntime{
			cfg:                   cfg,
			modelCatalog:          service,
			modelCatalogEndpoints: []modelcatalog.Endpoint{{Alias: "slow", Type: "fake", BaseURL: "http://slow"}},
		}, sess, updates)
		close(done)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("refresh setup blocked after cancellation")
	}
	select {
	case _, ok := <-updates:
		if ok {
			_, ok = <-updates
		}
		if ok {
			t.Fatal("refresh channel did not close")
		}
	case <-time.After(time.Second):
		t.Fatal("refresh channel did not close")
	}
}
