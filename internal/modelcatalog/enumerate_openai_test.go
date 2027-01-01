package modelcatalog

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"testing"
)

func TestOpenAIEnumerator(t *testing.T) {
	fixture, err := os.ReadFile("testdata/openai_models.json")
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			t.Errorf("path: got %q, want /v1/models", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer secret" {
			t.Errorf("authorization: got %q", got)
		}
		if got := r.Header.Get("X-Test"); got != "custom" {
			t.Errorf("custom header: got %q", got)
		}
		if got := r.Header.Get("ETag"); got != "" {
			t.Errorf("request etag: got %q", got)
		}
		w.Header().Set("ETag", "etag-1")
		_, _ = w.Write(fixture)
	}))
	defer server.Close()

	e := NewOpenAIEnumerator(server.Client())
	result, err := e.Enumerate(context.Background(), Endpoint{
		Alias: "main", Type: "openai", BaseURL: server.URL, APIKey: "secret",
		Headers: map[string]string{"X-Test": "custom", "Authorization": "wrong"},
	}, EnumerationOptions{ETag: "old"})
	if err != nil {
		t.Fatalf("Enumerate: %v", err)
	}
	if result.ETag != "etag-1" || result.NotModified {
		t.Fatalf("result metadata: %+v", result)
	}
	if len(result.Models) != 1 || result.Models[0].ID != "gpt-4.1" {
		t.Fatalf("models: %+v", result.Models)
	}
}

func TestLiteLLMModeOverridesHeuristic(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"embed-special","mode":"chat"},{"id":"ordinary","mode":"embedding"},{"id":"gpt-4.1"}]}`))
	}))
	defer server.Close()
	result, err := NewOpenAIEnumerator(server.Client()).Enumerate(context.Background(), Endpoint{Type: "litellm", BaseURL: server.URL}, EnumerationOptions{})
	if err != nil {
		t.Fatalf("Enumerate: %v", err)
	}
	if len(result.Models) != 2 || result.Models[0].ID != "embed-special" || result.Models[1].ID != "gpt-4.1" {
		t.Fatalf("models: %+v", result.Models)
	}
}

func TestOpenAIEnumeratorReadsMaxModelLenAndEfforts(t *testing.T) {
	fixture, err := os.ReadFile("testdata/openai_compat_models.json")
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(fixture)
	}))
	defer server.Close()

	result, err := NewOpenAIEnumerator(server.Client()).Enumerate(context.Background(), Endpoint{
		Alias: "radiance", Type: "openai_compat", BaseURL: server.URL,
	}, EnumerationOptions{})
	if err != nil {
		t.Fatalf("Enumerate: %v", err)
	}
	tests := []struct {
		id          string
		wantContext int
		wantEfforts []string
	}{
		{id: "main", wantContext: 200000, wantEfforts: []string{"none", "minimal", "low", "high", "xhigh"}},
		{id: "Qwen/Qwen3-8B", wantContext: 32768},
		{id: "plain"},
	}
	if len(result.Models) != len(tests) {
		t.Fatalf("models: got %d, want %d", len(result.Models), len(tests))
	}
	for i, tt := range tests {
		got := result.Models[i]
		if got.ID != tt.id || got.ContextLength != tt.wantContext || !reflect.DeepEqual(got.SupportedEfforts, tt.wantEfforts) {
			t.Errorf("model %q: id=%q context=%d efforts=%v, want context=%d efforts=%v",
				tt.id, got.ID, got.ContextLength, got.SupportedEfforts, tt.wantContext, tt.wantEfforts)
		}
	}
}

func TestOpenAIEnumeratorLenientExtensionFields(t *testing.T) {
	tests := []struct {
		name        string
		body        string
		wantContext int
		wantEfforts []string
	}{
		{name: "whole number", body: `{"data":[{"id":"m","max_model_len":200000}]}`, wantContext: 200000},
		{name: "zero", body: `{"data":[{"id":"m","max_model_len":0}]}`},
		{name: "negative", body: `{"data":[{"id":"m","max_model_len":-5}]}`},
		{name: "string", body: `{"data":[{"id":"m","max_model_len":"200000"}]}`},
		{name: "fraction", body: `{"data":[{"id":"m","max_model_len":200000.5}]}`},
		{name: "null", body: `{"data":[{"id":"m","max_model_len":null}]}`},
		{name: "overflow", body: `{"data":[{"id":"m","max_model_len":1e12}]}`},
		{name: "bool", body: `{"data":[{"id":"m","max_model_len":true}]}`},
		{name: "capabilities array", body: `{"data":[{"id":"m","capabilities":[]}]}`},
		{name: "capabilities null", body: `{"data":[{"id":"m","capabilities":null}]}`},
		{name: "capabilities string", body: `{"data":[{"id":"m","capabilities":"none"}]}`},
		{name: "efforts string", body: `{"data":[{"id":"m","capabilities":{"reasoning_efforts":"low"}}]}`},
		{name: "efforts numbers", body: `{"data":[{"id":"m","capabilities":{"reasoning_efforts":[1,2]}}]}`},
		{name: "efforts empty", body: `{"data":[{"id":"m","capabilities":{"reasoning_efforts":[]}}]}`},
		{
			name:        "efforts cleaned",
			body:        `{"data":[{"id":"m","capabilities":{"reasoning_efforts":["", " low ", "low"]}}]}`,
			wantEfforts: []string{"low"},
		},
		{
			name:        "efforts keeps strings and drops other elements",
			body:        `{"data":[{"id":"m","capabilities":{"reasoning_efforts":["low",1,"high"]}}]}`,
			wantEfforts: []string{"low", "high"},
		},
		{
			name:        "efforts drops null elements",
			body:        `{"data":[{"id":"m","capabilities":{"reasoning_efforts":["low",null,"high"]}}]}`,
			wantEfforts: []string{"low", "high"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(tt.body))
			}))
			defer server.Close()

			result, err := NewOpenAIEnumerator(server.Client()).Enumerate(context.Background(), Endpoint{
				Alias: "radiance", Type: "openai_compat", BaseURL: server.URL,
			}, EnumerationOptions{})
			if err != nil {
				t.Fatalf("Enumerate: %v", err)
			}
			if len(result.Models) != 1 || result.Models[0].ID != "m" {
				t.Fatalf("models: %+v, want one model with id m", result.Models)
			}
			got := result.Models[0]
			if got.ContextLength != tt.wantContext || !reflect.DeepEqual(got.SupportedEfforts, tt.wantEfforts) {
				t.Errorf("context=%d efforts=%v, want context=%d efforts=%v",
					got.ContextLength, got.SupportedEfforts, tt.wantContext, tt.wantEfforts)
			}
		})
	}
}

func TestOpenAIEnumeratorAbsentFieldsYieldZeroValues(t *testing.T) {
	tests := []struct {
		name         string
		providerType string
		body         string
		wantContext  int
	}{
		{name: "openai", providerType: "openai", body: `{"data":[{"id":"gpt-4.1"}]}`},
		{name: "mistral", providerType: "mistral", body: `{"data":[{"id":"mistral-large"}]}`},
		{name: "anthropic", providerType: "anthropic", body: `{"data":[{"id":"claude-sonnet-4"}]}`},
		{name: "opencode_go", providerType: "opencode_go", body: `{"data":[{"id":"zen-model"}]}`},
		{
			name:         "openai reads max_model_len",
			providerType: "openai",
			body:         `{"data":[{"id":"main","max_model_len":200000}]}`,
			wantContext:  200000,
		},
		{
			name:         "openai_compat reads max_model_len",
			providerType: "openai_compat",
			body:         `{"data":[{"id":"main","max_model_len":200000}]}`,
			wantContext:  200000,
		},
		{
			name:         "litellm reads max_model_len",
			providerType: "litellm",
			body:         `{"data":[{"id":"main","max_model_len":200000}]}`,
			wantContext:  200000,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(tt.body))
			}))
			defer server.Close()
			result, err := NewOpenAIEnumerator(server.Client()).Enumerate(context.Background(), Endpoint{
				Alias: "provider", Type: tt.providerType, BaseURL: server.URL,
			}, EnumerationOptions{})
			if err != nil {
				t.Fatalf("Enumerate: %v", err)
			}
			if len(result.Models) != 1 {
				t.Fatalf("models: %+v, want one", result.Models)
			}
			if got := result.Models[0].ContextLength; got != tt.wantContext {
				t.Errorf("context=%d, want %d", got, tt.wantContext)
			}
			if result.Models[0].SupportedEfforts != nil {
				t.Errorf("efforts=%v, want nil", result.Models[0].SupportedEfforts)
			}
		})
	}
}

func TestOpenAIEnumeratorErrors(t *testing.T) {
	for _, test := range []struct {
		name string
		code int
		body string
	}{
		{"status", http.StatusBadGateway, `{}`},
		{"malformed", http.StatusOK, `{`},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(test.code)
				_, _ = w.Write([]byte(test.body))
			}))
			defer server.Close()
			_, err := NewOpenAIEnumerator(server.Client()).Enumerate(context.Background(), Endpoint{Type: "openai", BaseURL: server.URL}, EnumerationOptions{})
			if err == nil {
				t.Fatal("Enumerate: expected error")
			}
		})
	}
}
