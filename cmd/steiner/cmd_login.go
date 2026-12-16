package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/oauth2"

	"github.com/luispabon/steiner/internal/oauth"
)

var codexOAuthScopes = []string{"openid", "profile", "email", "offline_access", "api.connectors.read", "api.connectors.invoke"}

func writeStatusLine(w io.Writer, format string, args ...any) error {
	if _, err := fmt.Fprintf(w, format, args...); err != nil {
		return fmt.Errorf("write status: %w", err)
	}
	return nil
}

func newLoginCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "login",
		Short: "Authenticate with supported providers",
	}
	cmd.AddCommand(newLoginCodexCommand())
	return cmd
}

const defaultCodexLoginTimeout = 120 * time.Second

// codexLoginOptions carries the CLI-only knobs of the Codex login flow. A zero
// value uses the defaults, so callers with no flags can pass an empty struct.
// timeout is applied only when timeoutSet is true, so a CLI --timeout of zero
// or less reaches context.WithTimeout unchanged.
type codexLoginOptions struct {
	timeout    time.Duration
	timeoutSet bool
	debugURL   bool
}

func (o codexLoginOptions) effectiveTimeout() time.Duration {
	if !o.timeoutSet {
		return defaultCodexLoginTimeout
	}
	return o.timeout
}

// runCodexLogin runs the Codex OAuth browser flow and saves the token. All
// browser-flow output goes to out.
func runCodexLogin(ctx context.Context, out io.Writer, opts codexLoginOptions) error {
	path, err := oauth.DefaultTokenPath()
	if err != nil {
		return fmt.Errorf("get token path: %w", err)
	}

	store := oauth.NewTokenStore(path)

	cfg := oauth.FlowConfig{
		Endpoint: oauth2.Endpoint{
			AuthURL:  oauth.CodexAuthURL,
			TokenURL: oauth.CodexTokenURL,
		},
		ClientID:     oauth.CodexClientID,
		RedirectURI:  oauth.CodexRedirectURI,
		CallbackPort: 1455,
		CallbackPath: "/auth/callback",
		Scopes:       append([]string(nil), codexOAuthScopes...),
		ExtraParams: map[string]string{
			"id_token_add_organizations": "true",
			"codex_cli_simplified_flow":  "true",
			"originator":                 "codex",
		},
	}

	if opts.debugURL {
		cfg.OnAuthURL = func(u string) {
			_, _ = fmt.Fprintf(out, "Auth URL: %s\n", u)
		}
	}

	if err := writeStatusLine(out, "Opening browser to authenticate with OpenAI...\n"); err != nil {
		return err
	}

	flowCtx, cancel := context.WithTimeout(ctx, opts.effectiveTimeout())
	defer cancel()

	token, err := oauth.RunAuthCodeFlow(flowCtx, cfg)
	if err != nil {
		return fmt.Errorf("run auth flow: %w", err)
	}
	token = withOptionalCodexAPIKey(flowCtx, token)

	// The save takes the token lock that refresh holds, so signing in while a
	// refresh is running cannot lose either write. The browser-auth timeout
	// above does not bound it; cancelling ctx stops a save that is still
	// waiting for the lock.
	if err := store.SaveLocked(ctx, token); err != nil {
		return fmt.Errorf("save token: %w", err)
	}

	if err := writeStatusLine(out, "Authenticated. Token saved to %s.\n", path); err != nil {
		return err
	}
	return nil
}

func newLoginCodexCommand() *cobra.Command {
	var timeout time.Duration
	var debugURL bool

	cmd := &cobra.Command{
		Use:   "codex",
		Short: "Authenticate with OpenAI Codex via OAuth",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runCodexLogin(cmd.Context(), cmd.OutOrStdout(), codexLoginOptions{timeout: timeout, timeoutSet: true, debugURL: debugURL})
		},
	}

	cmd.Flags().DurationVar(&timeout, "timeout", defaultCodexLoginTimeout, "how long to wait for browser auth")
	cmd.Flags().BoolVar(&debugURL, "debug-url", false, "print the full authorization URL before opening the browser")
	cmd.AddCommand(newLoginCodexStatusCommand())
	return cmd
}

func withOptionalCodexAPIKey(ctx context.Context, token *oauth2.Token) *oauth2.Token {
	idToken, _ := token.Extra("id_token").(string)
	apiKey, err := oauth.ExchangeOpenAIAPIKey(ctx, oauth.CodexTokenURL, oauth.CodexClientID, idToken, nil)
	if err != nil {
		return token
	}
	return oauth.WithOpenAIAPIKey(token, apiKey)
}

func newLoginCodexStatusCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show current Codex authentication status",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			path, err := oauth.DefaultTokenPath()
			if err != nil {
				return fmt.Errorf("get token path: %w", err)
			}

			store := oauth.NewTokenStore(path)

			token, err := store.Load()
			if err != nil {
				if errors.Is(err, oauth.ErrNoToken) {
					if err := writeStatusLine(cmd.OutOrStdout(), "Not authenticated. Run 'steiner login codex' to authenticate.\n"); err != nil {
						return err
					}
					return nil
				}
				return fmt.Errorf("load token: %w", err)
			}

			if token.Expiry.IsZero() {
				if err := writeStatusLine(cmd.OutOrStdout(), "Token expires: never\n"); err != nil {
					return err
				}
				if err := writeStatusLine(cmd.OutOrStdout(), "Status: valid\n"); err != nil {
					return err
				}
				return nil
			}

			remaining := time.Until(token.Expiry)
			minutes := int(remaining.Minutes())
			if err := writeStatusLine(cmd.OutOrStdout(), "Token expires: %s (in %d minutes)\n", token.Expiry.Format(time.RFC3339), minutes); err != nil {
				return err
			}

			if remaining < 5*time.Minute {
				if err := writeStatusLine(cmd.OutOrStdout(), "Status: needs refresh\n"); err != nil {
					return err
				}
			} else {
				if err := writeStatusLine(cmd.OutOrStdout(), "Status: valid\n"); err != nil {
					return err
				}
			}

			return nil
		},
	}
}
