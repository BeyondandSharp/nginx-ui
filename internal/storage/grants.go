package storage

import (
	"slices"
	"sort"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/storageapi"
)

const storeCapabilityPrefix = "store:"

// GrantsFromManifest returns the store collections a manifest grants. A module
// without the database permission gets none, and a collection is declared as
// "store:<owner>/<name>" in capabilities or provides.
func GrantsFromManifest(manifest agentapi.ModuleManifest) []storageapi.Collection {
	if !slices.Contains(manifest.Permissions, "database") && !slices.Contains(manifest.Permissions, "*") {
		return nil
	}
	seen := make(map[storageapi.Collection]bool)
	for _, names := range [][]string{manifest.Capabilities, manifest.Provides} {
		for _, name := range names {
			if !strings.HasPrefix(name, storeCapabilityPrefix) {
				continue
			}
			collection := strings.TrimSpace(strings.TrimPrefix(name, storeCapabilityPrefix))
			if collection == "" {
				continue
			}
			seen[storageapi.Collection(collection)] = true
		}
	}
	collections := make([]storageapi.Collection, 0, len(seen))
	for collection := range seen {
		collections = append(collections, collection)
	}
	sort.Slice(collections, func(i, j int) bool { return collections[i] < collections[j] })
	return collections
}

// GrantsSecrets reports whether a manifest may read plaintext secrets.
func GrantsSecrets(manifest agentapi.ModuleManifest) bool {
	return slices.Contains(manifest.Permissions, "secrets") || slices.Contains(manifest.Permissions, "*")
}

// ProvidedCollections returns the store collections a provider module owns:
// the "store:<owner>/<name>" entries in provides. It requires the database
// permission like any storage grant.
func ProvidedCollections(manifest agentapi.ModuleManifest) []storageapi.Collection {
	if !slices.Contains(manifest.Permissions, "database") && !slices.Contains(manifest.Permissions, "*") {
		return nil
	}
	seen := make(map[storageapi.Collection]bool)
	for _, name := range manifest.Provides {
		if !strings.HasPrefix(name, storeCapabilityPrefix) {
			continue
		}
		collection := strings.TrimSpace(strings.TrimPrefix(name, storeCapabilityPrefix))
		if collection != "" {
			seen[storageapi.Collection(collection)] = true
		}
	}
	collections := make([]storageapi.Collection, 0, len(seen))
	for collection := range seen {
		collections = append(collections, collection)
	}
	sort.Slice(collections, func(i, j int) bool { return collections[i] < collections[j] })
	return collections
}
