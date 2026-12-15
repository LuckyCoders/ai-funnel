package funnel

import (
	"strings"
	"time"
)

// USD per million tokens, verified 2026-11-11 against the linked vendor tables.
// Persist the estimate with the request so later price edits do not rewrite history.
// Requests that had no price yet are the exception: reprice fills those in at startup.
const openAIPrices = "https://developers.openai.com/api/docs/pricing"
const claudePrices = "https://platform.claude.com/docs/en/about-claude/pricing"
const pricingAsOf = "2026-12-11"

type rate struct{ input, output, read, writeMin, writeMax float64 }

var prices = map[string]rate{
	// GPT-6.2 and GPT-6.3 rates and the GPT-6.2 Ultrafast promotion verified on 2026-12-11.
	"gpt-6.3-astra":     {8, 40, .4, 10, 20},
	"gpt-6.2-sol":       {2, 10, .1, 2.5, 5},
	"gpt-6.2-astra":     {8, 40, .4, 10, 20},
	"gpt-6-sol":         {2, 10, .2, 2.5, 5},
	"gpt-5.6-terra":     {2, 12, .2, 2.5, 5},
	"gpt-5.6-luna":      {.2, 1.2, .02, .25, .5},
	"gpt-6-astra":       {10, 50, 1, 12.5, 25},
	"gpt-6.1-sol":       {2, 10, .1, 2.5, 5},
	"gpt-6.1-terra":     {1, 5, .05, 1.25, 2.5},
	"gpt-6-luna":        {.1, .5, .01, .125, .25},
	"gpt-5.6-sol":       {4, 20, .4, 5, 10},
	"codex-auto-review": {}, // Codex auto-review is not billed.
	"claude-fable-5-2":  {8, 40, .2, 10, 16},
	"claude-fable-5-1":  {10, 50, .25, 12.5, 20},
	"claude-fable-5":    {10, 50, 1, 12.5, 20},
	"claude-opus-5-5":   {4, 20, .2, 5, 8},
	"claude-opus-5":     {5, 25, .5, 6.25, 10},
	"claude-opus-4-8":   {5, 25, .5, 6.25, 10},
	"claude-opus-4-7":   {5, 25, .5, 6.25, 10},
	"claude-opus-4-6":   {5, 25, .5, 6.25, 10},
	"claude-opus-4-5":   {5, 25, .5, 6.25, 10},
	"claude-opus-4-1":   {15, 75, 1.5, 18.75, 30},
	"claude-opus-4":     {15, 75, 1.5, 18.75, 30},
	"claude-sonnet-5-5": {2, 10, .1, 2.5, 4},
	"claude-sonnet-5":   {2, 10, .2, 2.5, 4},
	"claude-sonnet-4-6": {3, 15, .3, 3.75, 6},
	"claude-sonnet-4-5": {3, 15, .3, 3.75, 6},
	"claude-sonnet-4":   {3, 15, .3, 3.75, 6},
	"claude-haiku-5-5":  {.1, .5, .01, .125, .2},
	"claude-haiku-4-5":  {1, 5, .1, 1.25, 2},
	"claude-haiku-3-5":  {.8, 4, .08, 1, 1.6},
}

// at is when the request was made, for prices that change on a date.
func estimateCost(provider, model, tier string, t Tokens, requestedAt ...time.Time) Cost {
	at := now()
	if len(requestedAt) > 0 {
		at = requestedAt[0]
	}
	c := Cost{Model: model, Tier: tier, Version: "2026-11-11"}
	name := strings.TrimSpace(strings.Split(model, "(")[0])
	name = strings.TrimSuffix(name, "-latest")
	// A custom upstream serving a GPT model, often listed as "openai/gpt-...",
	// is estimated at OpenAI's published price. What it really charges is unknown.
	custom := provider == "custom"
	if custom {
		if id, modelTier, ok := normalizeOpenRouterModel(model); ok {
			return estimateOpenRouter(model, id, tier, modelTier, t)
		}
	}
	if name = strings.TrimPrefix(name, "openai/"); custom && strings.HasPrefix(name, "gpt") {
		provider = "codex"
	}
	if provider != "codex" && provider != "claude" {
		c.Note = "No verified provider price"
		return c
	}
	// Dated model snapshots use their family's published price.
	if i := strings.LastIndex(name, "-20"); i > 0 && len(name[i+1:]) == 8 {
		name = name[:i]
	}
	gpt62 := name == "gpt-6.2-sol" || name == "gpt-6.2-astra"
	gpt63 := name == "gpt-6.3-astra"
	if gpt62 || gpt63 {
		c.Version = pricingAsOf
	}
	p, ok := prices[name]
	if !ok {
		c.Note = "No verified model price"
		return c
	}
	if t.Unclassified > 0 {
		c.Note = "Provider did not classify all tokens"
		return c
	}
	if name == "claude-haiku-5-5" && t.Input+t.CacheRead+t.CacheWrite > 100000 {
		p = rate{.5, 2.5, .05, .625, 1}
	}
	multiplier := 1.0
	switch tier {
	case "", "auto", "default", "standard":
	case "flex", "batch":
		// OpenAI adds no Flex price for new models, starting with GPT-6.2.
		if provider != "codex" || (gpt62 || gpt63) && tier == "flex" {
			c.Note = "Unverified service tier"
			return c
		}
		multiplier = .5
	case "priority", "fast":
		if provider == "codex" {
			multiplier = 2
		} else if name == "claude-fable-5-2" || name == "claude-opus-5-5" || name == "claude-opus-5" || name == "claude-opus-4-8" {
			multiplier = 2
		} else {
			c.Note = "Unverified fast-mode price"
			return c
		}
	case "ultrafast":
		// GPT-6.3 has no published Ultrafast price.
		if provider == "codex" && !gpt63 {
			multiplier = 6
			// GPT-6.2's 3x promotion ends after February 28, Pacific time.
			if gpt62 && at.Before(time.Date(2027, time.March, 1, 8, 0, 0, 0, time.UTC)) {
				multiplier = 3
			}
		} else {
			c.Note = "Unverified service tier"
			return c
		}
	default:
		c.Note = "Unverified service tier"
		return c
	}
	if provider == "codex" && t.Input+t.CacheRead+t.CacheWrite > 272000 {
		p.input *= 2
		p.read *= 2
		p.writeMin *= 2
		p.writeMax *= 2
		p.output *= 1.5
	}
	fill(&c, t, p, multiplier)
	if custom {
		c.Note = "Estimated at OpenAI's published price"
	}
	if t.CacheWrite > 0 {
		c.Note = "Cache-write retention not reported; range uses published short/long retention prices"
	}
	return c
}

func fill(c *Cost, t Tokens, p rate, multiplier float64) {
	c.Input = float64(t.Input) * p.input / 1e6 * multiplier
	c.Output = float64(t.Output) * p.output / 1e6 * multiplier
	c.Reasoning = float64(t.Reasoning) * p.output / 1e6 * multiplier
	c.CacheRead = float64(t.CacheRead) * p.read / 1e6 * multiplier
	c.CacheWrite = float64(t.CacheWrite) * p.writeMin / 1e6 * multiplier
	c.Min = c.Input + c.Output + c.Reasoning + c.CacheRead + c.CacheWrite
	c.Max = c.Min + float64(t.CacheWrite)*(p.writeMax-p.writeMin)/1e6*multiplier
	c.Priced = true
}

func estimateOpenRouter(model, id, tier, modelTier string, t Tokens) Cost {
	c := Cost{Model: model, Tier: tier, Note: "Estimated at OpenRouter's endpoint price"}
	set := openRouterRates.Load()
	if set == nil {
		c.Note = "OpenRouter prices not loaded"
		return c
	}
	tiers, ok := set.models[id]
	if !ok {
		c.Note = "No verified model price"
		return c
	}
	if t.Unclassified > 0 {
		c.Note = "Provider did not classify all tokens"
		return c
	}
	switch tier {
	case "", "auto", "default", "standard":
		tier = "standard"
	}
	if modelTier != "" {
		if tier != "standard" && tier != modelTier {
			c.Note = "Model variant conflicts with service tier"
			return c
		}
		tier = modelTier
		c.Tier = tier
	}
	p, ok := tiers[tier]
	if !ok {
		c.Note = "Unverified service tier"
		return c
	}
	c.Version = set.asOf
	fill(&c, t, p, 1)
	return c
}

func estimateCostAt(provider, model, tier string, t Tokens, at time.Time) Cost {
	return estimateCost(provider, model, tier, t, at)
}
