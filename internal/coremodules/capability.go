package coremodules

import (
	"slices"
)

// CapabilityProvider describes one enabled and healthy module that exposes a
// capability. Providers are local to the core that hosts the module; the node
// dispatcher resolves a remote provider separately.
type CapabilityProvider struct {
	Module  string
	Version string
}

// Providers returns the enabled and healthy modules that provide capability,
// sorted by module name. A disabled or unhealthy module is not a provider.
func (h *Host) Providers(capability string) []CapabilityProvider {
	h.mu.Lock()
	candidates := make([]CapabilityProvider, 0)
	for name, item := range h.modules {
		if !item.installed || !item.enabled {
			continue
		}
		if !slices.Contains(item.manifest.Provides, capability) {
			continue
		}
		candidates = append(candidates, CapabilityProvider{Module: name, Version: item.manifest.Version})
	}
	h.mu.Unlock()
	slices.SortFunc(candidates, func(left, right CapabilityProvider) int {
		if left.Module < right.Module {
			return -1
		}
		if left.Module > right.Module {
			return 1
		}
		return 0
	})
	providers := candidates[:0]
	for _, candidate := range candidates {
		if h.Health(candidate.Module) == "healthy" {
			providers = append(providers, candidate)
		}
	}
	return providers
}

// CapabilityAvailable reports whether at least one enabled and healthy local
// module provides the capability.
func (h *Host) CapabilityAvailable(capability string) bool {
	return len(h.Providers(capability)) > 0
}
