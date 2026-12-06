package cert

import (
	"path/filepath"
	"testing"

	"github.com/0xJacky/Nginx-UI/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCertIDsForNodeUsesDelegationSyncTargetsAndReferences(t *testing.T) {
	db := withDelegationDB(t)
	confDir := withSyncConfDir(t, map[string]string{
		"sites-enabled/referenced": `server {
    listen 443 ssl;
    ssl_certificate ssl/referenced/fullchain.cer;
    ssl_certificate_key ssl/referenced/private.key;
}
`,
	})

	delegated := &model.Cert{Name: "delegated", DelegatedNodeID: 7}
	synced := &model.Cert{Name: "synced", SyncNodeIds: []uint64{7}}
	referenced := &model.Cert{
		Name:               "referenced",
		SSLCertificatePath: filepath.Join(confDir, "ssl/referenced/fullchain.cer"),
	}
	other := &model.Cert{Name: "other", SyncNodeIds: []uint64{8}}
	for _, record := range []*model.Cert{delegated, synced, referenced, other} {
		require.NoError(t, db.Create(record).Error)
	}

	// The site loads the certificate and is synced to node 7 only, so the
	// certificate belongs to node 7 even without an explicit sync target.
	site := &model.Site{
		Path:        filepath.Join(confDir, "sites-enabled/referenced"),
		SyncNodeIDs: []uint64{7},
	}
	require.NoError(t, db.Create(site).Error)

	ids, err := CertIDsForNode(7)
	require.NoError(t, err)
	assert.True(t, ids[delegated.ID])
	assert.True(t, ids[synced.ID])
	assert.True(t, ids[referenced.ID])
	assert.False(t, ids[other.ID])

	otherIDs, err := CertIDsForNode(8)
	require.NoError(t, err)
	assert.True(t, otherIDs[other.ID])
	assert.False(t, otherIDs[delegated.ID])
	assert.False(t, otherIDs[synced.ID])
	assert.False(t, otherIDs[referenced.ID])

	// No node and the local instance: no scope.
	empty, err := CertIDsForNode(0)
	require.NoError(t, err)
	assert.Empty(t, empty)
}

func TestSyncedToNodeFollowsNamespaceSyncTargets(t *testing.T) {
	db := withDelegationDB(t)
	confDir := withSyncConfDir(t, map[string]string{
		"sites-enabled/namespaced": `server {
    listen 443 ssl;
    ssl_certificate ssl/namespaced/fullchain.cer;
    ssl_certificate_key ssl/namespaced/private.key;
}
`,
	})

	namespace := &model.Namespace{Name: "ns", SyncNodeIds: []uint64{11}}
	require.NoError(t, db.Create(namespace).Error)
	site := &model.Site{
		Path:        filepath.Join(confDir, "sites-enabled/namespaced"),
		NamespaceID: namespace.ID,
	}
	require.NoError(t, db.Create(site).Error)

	certModel := &model.Cert{
		Name:               "namespaced",
		SSLCertificatePath: filepath.Join(confDir, "ssl/namespaced/fullchain.cer"),
	}
	require.NoError(t, db.Create(certModel).Error)

	assert.True(t, SyncedToNode(certModel, 11), "the namespace sync target owns the certificate")
	assert.False(t, SyncedToNode(certModel, 12))
	assert.False(t, SyncedToNode(nil, 11))
	assert.False(t, SyncedToNode(certModel, 0))
}
