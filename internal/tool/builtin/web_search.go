package builtin

import (
	"context"
	"errors"
	"fmt"

	"github.com/deepnoodle-ai/wonton/web"

	"github.com/luispabon/steiner/internal/tool"
)

type webSearchResultItem struct {
	URL         string `json:"url"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
}

// NewWebSearchTool creates a ToolDef for the web_search tool backed by any web.Searcher.
func NewWebSearchTool(searcher web.Searcher) tool.ToolDef {
	return tool.ToolDef{
		Name:            "web_search",
		ParallelSafe:    true,
		Description:     "Search the web for information. Returns results with URL, title, and description.",
		ParameterSchema: WebSearchSchema(),
		Handler: typedHandler(typedHandlerOptions[WebSearchInput]{
			name: "web_search",
			prepare: func(in *WebSearchInput) error {
				normalizeWebSearch(in)
				return nil
			},
			run: func(ctx context.Context, in WebSearchInput) (any, error) {
				if in.Query == "" {
					return nil, errors.New("web_search: query is required")
				}

				if searcher == nil {
					return nil, errors.New("web_search: search backend is unavailable")
				}

				result, err := searcher.Search(ctx, &web.SearchInput{
					Query: in.Query,
					Limit: in.Limit,
				})
				if err != nil {
					return nil, fmt.Errorf("web_search: %w", err)
				}

				if result == nil {
					return nil, errors.New("web_search: searcher returned nil result")
				}

				items := make([]webSearchResultItem, len(result.Items))
				for i, item := range result.Items {
					items[i] = webSearchResultItem{
						URL:         item.URL,
						Title:       item.Title,
						Description: item.Description,
					}
				}

				return items, nil
			},
		}),
	}
}
