package main

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// snapshotSeedParams seeds two sites in reverse alphabetical path order so the
// snapshot id ordering is distinguishable from a path ordering.
func snapshotSeedParams() map[string]any {
	return map[string]any{
		"node_key": "7",
		"namespaces": []map[string]any{{
			"id":   5,
			"name": "production",
		}},
		"sites": []map[string]any{
			{
				"path":           "sites-available/zz-first",
				"description":    "first",
				"advanced":       true,
				"namespace_id":   5,
				"sync_node_ids":  []uint64{7},
				"remote_enabled": true,
				"managed_by":     "ingress:demo",
			},
			{
				"path":         "sites-available/aa-second",
				"description":  "second",
				"namespace_id": 5,
			},
		},
		"streams": []map[string]any{{
			"path":           "streams-available/app.conf",
			"namespace_id":   5,
			"sync_node_ids":  []uint64{7},
			"remote_enabled": true,
		}},
		"access_lists": []map[string]any{{
			"name":     "Node ACL",
			"slug":     "node-acl",
			"fallback": "deny",
			"rules": []map[string]any{{
				"type":  "allow",
				"value": "10.0.0.0/8",
			}},
		}},
		"upstream_configs": []map[string]any{{
			"socket":  "127.0.0.1:8080",
			"enabled": true,
		}},
	}
}

func TestProtocolSiteSnapshotEmptyDatabase(t *testing.T) {
	fixture := newProtocolFixture(t)
	responses := runProtocol(t, fixture.getenv, requestLine(t, "site.snapshot", map[string]any{"node_key": "7"}))
	require.Len(t, responses, 1)
	response := responses[0]
	require.Equal(t, true, response["ok"], response)
	for _, key := range []string{"sites", "streams", "access_lists", "upstream_configs"} {
		require.Equal(t, []any{}, response[key], "%s must be an empty array", key)
	}
}

func TestProtocolSiteSnapshotReturnsNodeRecords(t *testing.T) {
	fixture := newProtocolFixture(t)
	seed := requestLine(t, "db.seed", snapshotSeedParams())
	seeded := runProtocol(t, fixture.getenv, seed)
	require.Len(t, seeded, 1)
	require.Equal(t, true, seeded[0]["ok"], seeded[0])

	responses := runProtocol(t, fixture.getenv, requestLine(t, "site.snapshot", map[string]any{"node_key": "7"}))
	require.Len(t, responses, 1)
	response := responses[0]
	require.Equal(t, true, response["ok"], response)

	sites, ok := response["sites"].([]any)
	require.True(t, ok)
	require.Len(t, sites, 2)
	first, ok := sites[0].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "sites-available/zz-first", first["path"])
	require.Equal(t, "first", first["description"])
	require.Equal(t, true, first["advanced"])
	require.EqualValues(t, 5, first["namespace_id"])
	require.Equal(t, []any{float64(7)}, first["sync_node_ids"])
	require.Equal(t, true, first["remote_enabled"])
	require.Equal(t, "ingress:demo", first["managed_by"])
	second, ok := sites[1].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "sites-available/aa-second", second["path"], "sites are ordered by id, not path")
	require.Less(t, first["id"], second["id"])

	streams, ok := response["streams"].([]any)
	require.True(t, ok)
	require.Len(t, streams, 1)
	stream, ok := streams[0].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "streams-available/app.conf", stream["path"])
	require.Equal(t, true, stream["remote_enabled"])

	lists, ok := response["access_lists"].([]any)
	require.True(t, ok)
	require.Len(t, lists, 1)
	list, ok := lists[0].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "node-acl", list["slug"])
	require.Equal(t, "deny", list["fallback"])
	rules, ok := list["rules"].([]any)
	require.True(t, ok)
	require.Len(t, rules, 1)
	rule, ok := rules[0].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "allow", rule["type"])
	require.Equal(t, "10.0.0.0/8", rule["value"])

	upstreams, ok := response["upstream_configs"].([]any)
	require.True(t, ok)
	require.Len(t, upstreams, 1)
	upstream, ok := upstreams[0].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "127.0.0.1:8080", upstream["socket"])
	require.Equal(t, true, upstream["enabled"])

	// The snapshot never carries file contents.
	encoded, err := json.Marshal(response)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "content")
	require.NotContains(t, string(encoded), "server {")
}

func TestProtocolSiteSnapshotRequiresNodeKey(t *testing.T) {
	fixture := newProtocolFixture(t)
	responses := runProtocol(t, fixture.getenv, requestLine(t, "site.snapshot", map[string]any{"node_key": "../outside"}))
	require.Len(t, responses, 1)
	require.Equal(t, false, responses[0]["ok"])
	require.Contains(t, responses[0]["error"], "invalid node key")
}
