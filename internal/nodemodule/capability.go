package nodemodule

import (
	"context"
	"slices"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/model"
)

// CapabilityProvider describes one module that provides a capability on the
// selected node.
type CapabilityProvider struct {
	Module string `json:"module"`
	Scope  string `json:"scope"`
	Health string `json:"health,omitempty"`
}

// CapabilityState is the resolved state of one capability on the selected
// node: available when at least one enabled and healthy module provides it.
type CapabilityState struct {
	Available bool                 `json:"available"`
	Providers []CapabilityProvider `json:"providers"`
}

// Capabilities resolves every capability mentioned by the modules of the
// selected node. Providers come from installed, enabled, active and healthy
// modules; a required capability with no provider is reported as disabled.
//
// The resolution is scoped to the selected node. A controller-local feature
// preferring its own provider over a remote one is expressed by the UI feature
// flags today and remains a separate step.
func Capabilities(ctx context.Context, node *model.Node, client *agentclient.Client) (map[string]CapabilityState, error) {
	modules, err := List(ctx, node, client)
	if err != nil {
		return nil, err
	}
	states := make(map[string]CapabilityState)
	for _, module := range modules {
		if !module.Installed || !module.Enabled || !module.Active || module.Error != "" {
			continue
		}
		for _, capability := range module.Provides {
			state := states[capability]
			state.Providers = append(state.Providers, CapabilityProvider{
				Module: module.Name, Scope: module.Scope, Health: module.Health,
			})
			states[capability] = state
		}
	}
	for _, module := range modules {
		if !module.Installed || !module.Enabled {
			continue
		}
		for _, capability := range module.Capabilities {
			if _, ok := states[capability]; !ok {
				states[capability] = CapabilityState{}
			}
		}
	}
	for capability, state := range states {
		providers := state.Providers[:0]
		for _, provider := range state.Providers {
			if provider.Health == "" || provider.Health == "healthy" {
				providers = append(providers, provider)
			}
		}
		slices.SortFunc(providers, func(left, right CapabilityProvider) int {
			if left.Scope != right.Scope {
				return compareStrings(left.Scope, right.Scope)
			}
			return compareStrings(left.Module, right.Module)
		})
		state.Providers = providers
		state.Available = len(providers) > 0
		states[capability] = state
	}
	return states, nil
}

func compareStrings(left, right string) int {
	switch {
	case left < right:
		return -1
	case left > right:
		return 1
	default:
		return 0
	}
}
