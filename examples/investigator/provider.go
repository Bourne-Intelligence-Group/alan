package main

import (
	"errors"
	"net/url"

	"github.com/Bourne-Intelligence-Group/alan/adapters/anthropic"
	"github.com/Bourne-Intelligence-Group/alan/adapters/openai"
	"github.com/Bourne-Intelligence-Group/alan/effects"
)

// modelProvider describes one model adapter the investigator can deploy. The
// retained endpoint selects it, so a store created for one provider keeps
// preparing byte-identical requests for that provider after the default changes.
type modelProvider struct {
	name, protocol, official, path, keyVariable string
	build                                       func(providerConfig, string) (effects.Adapter, error)
	verify                                      func(effects.Prepared, effects.Candidate) error
	unverifiable                                error
	// clientRequestID is the outgoing correlation header, where the provider has one.
	clientRequestID func(string) string
}

// Claude is listed first: it is the provider an omitted endpoint selects.
var modelProviders = []modelProvider{
	{
		name: "Claude Messages", protocol: anthropic.Protocol, official: anthropic.OfficialEndpoint, path: "/v1/messages", keyVariable: "ANTHROPIC_API_KEY",
		build: func(cfg providerConfig, key string) (effects.Adapter, error) {
			return anthropic.New(anthropic.Config{
				APIKey: key, Model: cfg.Model, Endpoint: cfg.Endpoint, Effort: cfg.Effort,
				MaxOutputTokens: cfg.MaxOutputTokens, MaxResponseBytes: cfg.MaxResponseBytes,
			})
		},
		verify: anthropic.VerifyResponseEvidence, unverifiable: anthropic.ErrUnverifiableResponseEvidence,
	},
	{
		name: "OpenAI Responses", protocol: "openai/responses/v1", official: "https://api.openai.com/v1/responses", path: "/v1/responses", keyVariable: "OPENAI_API_KEY",
		build: func(cfg providerConfig, key string) (effects.Adapter, error) {
			if cfg.Effort != "" {
				return nil, errors.New("effort applies only to the Claude Messages provider")
			}
			return openai.New(openai.Config{
				APIKey: key, Model: cfg.Model, Endpoint: cfg.Endpoint,
				MaxOutputTokens: cfg.MaxOutputTokens, MaxResponseBytes: cfg.MaxResponseBytes,
			})
		},
		verify: openai.VerifyResponseEvidence, unverifiable: openai.ErrUnverifiableResponseEvidence,
		clientRequestID: openai.ClientRequestID,
	},
}

var defaultEndpoint = modelProviders[0].official

// providerFor selects by the official URL or by the path of a literal
// loopback HTTP endpoint. The adapter itself checks the endpoint authority.
func providerFor(endpoint string) (modelProvider, bool) {
	for _, p := range modelProviders {
		if endpoint == p.official {
			return p, true
		}
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "http" || u.ForceQuery {
		return modelProvider{}, false
	}
	for _, p := range modelProviders {
		if u.EscapedPath() == p.path {
			return p, true
		}
	}
	return modelProvider{}, false
}

func providerForProtocol(protocol string) (modelProvider, bool) {
	for _, p := range modelProviders {
		if protocol == p.protocol {
			return p, true
		}
	}
	return modelProvider{}, false
}

// official reports whether the endpoint is a provider's production URL, which
// needs --live and a real credential.
func (p modelProvider) isOfficial(endpoint string) bool { return endpoint == p.official }

func modelProtocols() map[string]bool {
	protocols := map[string]bool{}
	for _, p := range modelProviders {
		protocols[p.protocol] = true
	}
	return protocols
}
