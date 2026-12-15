package funnel

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const openRouterAPI = "https://openrouter.ai/api/v1"
const openRouterPricesURL = "https://openrouter.ai/google/gemini-3.8-flash"

// openRouterModels maps a Gemini model name to its OpenRouter ID. The batch
// rate comes from the same ID with the batch suffix.
var openRouterModels = map[string]string{"gemini-3.8-flash": "google/gemini-3.8-flash"}

// openRouterRates holds the loaded prices. It stays nil until a load succeeds.
var openRouterRates atomic.Pointer[priceSet]

type priceSet struct {
	asOf   string
	models map[string]map[string]rate
}

type endpointPrice struct {
	tag  string
	rate rate
}

func normalizeOpenRouterModel(model string) (string, string, bool) {
	name := strings.ToLower(strings.TrimSpace(strings.SplitN(model, "(", 2)[0]))
	if index := strings.LastIndex(name, "/"); index >= 0 {
		name = name[index+1:]
	}
	name, variant, hasVariant := strings.Cut(name, ":")
	if hasVariant && variant != "batch" {
		return "", "", false
	}
	name = strings.TrimSuffix(name, "-latest")
	id, ok := openRouterModels[name]
	return id, variant, ok
}

// LoadOpenRouterPrices reads Gemini endpoint prices from OpenRouter's public
// model list, which needs no key. Requests made before a successful load stay
// unpriced until the next start reprices them.
func LoadOpenRouterPrices(ctx context.Context) error {
	return loadOpenRouterPrices(ctx, openRouterAPI)
}

func loadOpenRouterPrices(ctx context.Context, api string) error {
	set := priceSet{asOf: now().Format("2006-01-02"), models: map[string]map[string]rate{}}
	for _, id := range openRouterModels {
		endpoints, err := fetchEndpoints(ctx, api, id)
		if err != nil {
			return err
		}
		batch, err := fetchEndpoints(ctx, api, id+":batch")
		if err != nil {
			return err
		}
		tiers := map[string]rate{}
		for tier, tag := range map[string]string{"standard": "google-ai-studio", "flex": "google-ai-studio/flex", "priority": "google-ai-studio/priority"} {
			r, ok := endpointRate(endpoints, tag)
			if !ok {
				return fmt.Errorf("OpenRouter has no %s endpoint for %s", tag, id)
			}
			tiers[tier] = r
		}
		if len(batch) == 0 {
			return fmt.Errorf("OpenRouter has no endpoint for %s:batch", id)
		}
		tiers["batch"] = batch[0].rate
		set.models[id] = tiers
	}
	openRouterRates.Store(&set)
	return nil
}

func endpointRate(endpoints []endpointPrice, tag string) (rate, bool) {
	for _, e := range endpoints {
		if e.tag == tag {
			return e.rate, true
		}
	}
	return rate{}, false
}

func fetchEndpoints(ctx context.Context, api, id string) ([]endpointPrice, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, api+"/models/"+id+"/endpoints", nil)
	if err != nil {
		return nil, err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("OpenRouter returned %s for %s", response.Status, id)
	}
	var body struct {
		Data struct {
			Endpoints []struct {
				Tag     string `json:"tag"`
				Pricing struct {
					Prompt         string `json:"prompt"`
					Completion     string `json:"completion"`
					InputCacheRead string `json:"input_cache_read"`
				} `json:"pricing"`
			} `json:"endpoints"`
		} `json:"data"`
	}
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		return nil, err
	}
	prices := make([]endpointPrice, 0, len(body.Data.Endpoints))
	for _, e := range body.Data.Endpoints {
		r, err := parsePerToken(e.Pricing.Prompt, e.Pricing.Completion, e.Pricing.InputCacheRead)
		if err != nil {
			return nil, fmt.Errorf("%s %s: %w", id, e.Tag, err)
		}
		prices = append(prices, endpointPrice{tag: e.Tag, rate: r})
	}
	return prices, nil
}

// parsePerToken converts OpenRouter's per-token USD strings to USD per 1M tokens.
func parsePerToken(prompt, completion, cacheRead string) (rate, error) {
	var r rate
	for _, field := range []struct {
		text string
		dst  *float64
	}{{prompt, &r.input}, {completion, &r.output}, {cacheRead, &r.read}} {
		value, err := strconv.ParseFloat(field.text, 64)
		if err != nil {
			return rate{}, err
		}
		*field.dst = value * 1e6
	}
	return r, nil
}
