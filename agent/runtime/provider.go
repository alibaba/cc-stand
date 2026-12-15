package agentruntime

// GetProviderModels returns the configured model options for the active provider.
func GetProviderModels(providers []ProviderConfig, activeIdx int) []ModelOption {
	if activeIdx < 0 || activeIdx >= len(providers) {
		return nil
	}
	return providers[activeIdx].Models
}

// GetProviderModel returns the configured model for the active provider.
// If the active provider has no explicit model, fallback is returned.
func GetProviderModel(providers []ProviderConfig, activeIdx int, fallback string) string {
	if activeIdx < 0 || activeIdx >= len(providers) {
		return fallback
	}
	if model := providers[activeIdx].Model; model != "" {
		return model
	}
	return fallback
}
