package funnel

import (
	"context"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy"
)

// codexModelShim lists GPT-6.3 Astra for Codex accounts until the SDK catalog
// does. Without it the SDK answers "unknown provider for model" before the
// request reaches OpenAI. On 2026-12-11 OpenAI served the model to a Plus
// account and refused it to free ones, so it is added wherever GPT-6.2 Astra
// is listed, with that model's limits. Once the SDK lists it, this does
// nothing; a scheduled check opens a PR to delete this file when
// router-for-me/models has it.
type codexModelShim struct{}

func (codexModelShim) OnModelsRegistered(_ context.Context, provider, clientID string, _ []*cliproxy.ModelInfo) {
	if provider != "codex" {
		return
	}
	registry := cliproxy.GlobalModelRegistry()
	models, epoch := registry.GetModelsAndEpochForClient(clientID)
	var template *cliproxy.ModelInfo
	for _, m := range models {
		switch m.ID {
		case "gpt-6.3-astra":
			return
		case "gpt-6.2-astra":
			template = m
		}
	}
	if template == nil {
		return
	}
	added := *template
	// Reset every routing identity field so requests go upstream as GPT-6.3 Astra.
	added.ID, added.SourceModelID, added.MetadataModelID, added.OAuthAlias, added.OAuthAliasSource = "gpt-6.3-astra", "", "", "", ""
	added.DisplayName, added.Version, added.Description = "GPT 6.3 Astra", "gpt-6.3", ""
	// The epoch fence skips this if the SDK registered a newer list meanwhile;
	// that registration calls the hook again.
	registry.RegisterClientIfEpochCurrent(clientID, provider, epoch, append(models, &added), func() bool { return true })
}

func (codexModelShim) OnModelsUnregistered(context.Context, string, string) {}
