package sites

import (
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/stretchr/testify/require"
)

func TestParseAccessList(t *testing.T) {
	content := "# Managed by Nginx UI: access list \"Office\" (office).\n" +
		"# Changes made to this file are overwritten when the list is saved in Nginx UI.\n" +
		"allow 10.0.0.0/8; # LAN\n" +
		"deny 1.2.3.4;\n" +
		"allow all;\n"
	list, err := parseAccessList("office.conf", content)
	require.NoError(t, err)
	require.Equal(t, "Office", list.Name)
	require.Equal(t, "office", list.Slug)
	require.Equal(t, model.AccessFallbackAllow, list.Fallback)
	require.Len(t, list.Rules, 2)
	require.Equal(t, model.AccessRuleAllow, list.Rules[0].Type)
	require.Equal(t, "10.0.0.0/8", list.Rules[0].Value)
	require.Equal(t, "LAN", list.Rules[0].Note)
	require.Equal(t, model.AccessRuleDeny, list.Rules[1].Type)

	_, err = parseAccessList("bad name.conf", content)
	require.Error(t, err)
	_, err = parseAccessList("office.conf", "not a rule\n")
	require.Error(t, err)
}

func TestResolveCertificateKey(t *testing.T) {
	entries := []agentapi.InventoryEntry{
		{Kind: "certificate", Path: "/etc/letsencrypt/live/a/fullchain.pem"},
		{Kind: "certificate", Path: "/etc/letsencrypt/live/a/privkey.pem"},
		{Kind: "certificate", Path: "/etc/nginx/ssl/pair.crt"},
		{Kind: "certificate", Path: "/etc/nginx/ssl/pair.key"},
	}
	key, ok := resolveCertificateKey(entries, "/etc/letsencrypt/live/a/fullchain.pem")
	require.True(t, ok)
	require.Equal(t, "/etc/letsencrypt/live/a/privkey.pem", key)

	key, ok = resolveCertificateKey(entries, "/etc/nginx/ssl/pair.crt")
	require.True(t, ok)
	require.Equal(t, "/etc/nginx/ssl/pair.key", key)

	_, ok = resolveCertificateKey(entries, "/etc/nginx/ssl/missing.crt")
	require.False(t, ok)
}
