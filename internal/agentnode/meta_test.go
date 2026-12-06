package agentnode

import (
	"context"
	"testing"

	"github.com/0xJacky/Nginx-UI/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSiteMetaCRUD(t *testing.T) {
	withTestSettings(t)
	newTestDB(t)
	ctx := context.Background()

	meta, err := SiteMetaFor(ctx, 1, "luci")
	require.NoError(t, err)
	assert.Equal(t, SiteMeta{}, meta, "a site without metadata starts empty")

	require.NoError(t, SaveSiteMeta(ctx, 1, "luci", SiteMeta{Description: "router", Advanced: true}))
	meta, err = SiteMetaFor(ctx, 1, "luci")
	require.NoError(t, err)
	assert.Equal(t, SiteMeta{Description: "router", Advanced: true}, meta)

	// Saving again updates the same row instead of failing on the unique index.
	require.NoError(t, SaveSiteMeta(ctx, 1, "luci", SiteMeta{Description: "router 2", Advanced: false}))
	meta, err = SiteMetaFor(ctx, 1, "luci")
	require.NoError(t, err)
	assert.Equal(t, SiteMeta{Description: "router 2", Advanced: false}, meta)

	// Metadata is scoped by node.
	meta, err = SiteMetaFor(ctx, 2, "luci")
	require.NoError(t, err)
	assert.Equal(t, SiteMeta{}, meta)

	require.NoError(t, SaveSiteMeta(ctx, 2, "luci", SiteMeta{Description: "other node"}))
	meta, err = SiteMetaFor(ctx, 1, "luci")
	require.NoError(t, err)
	assert.Equal(t, "router 2", meta.Description)

	// Sites are scoped by name too.
	meta, err = SiteMetaFor(ctx, 1, "www")
	require.NoError(t, err)
	assert.Equal(t, SiteMeta{}, meta)

	assert.Error(t, SaveSiteMeta(ctx, 0, "luci", SiteMeta{}))
	assert.Error(t, SaveSiteMeta(ctx, 1, "", SiteMeta{}))
}

func TestUpstreamSocketEnabled(t *testing.T) {
	withTestSettings(t)
	newTestDB(t)
	ctx := context.Background()

	// An unset socket is enabled.
	enabled, err := SocketEnabled(ctx, 1, "127.0.0.1:8080")
	require.NoError(t, err)
	assert.True(t, enabled)

	require.NoError(t, SetSocketEnabled(ctx, 1, "127.0.0.1:8080", false))
	enabled, err = SocketEnabled(ctx, 1, "127.0.0.1:8080")
	require.NoError(t, err)
	assert.False(t, enabled)

	// Saving again updates the row.
	require.NoError(t, SetSocketEnabled(ctx, 1, "127.0.0.1:8080", true))
	enabled, err = SocketEnabled(ctx, 1, "127.0.0.1:8080")
	require.NoError(t, err)
	assert.True(t, enabled)

	// The flag is scoped by node and socket.
	enabled, err = SocketEnabled(ctx, 1, "unix:/run/php-fpm.sock")
	require.NoError(t, err)
	assert.True(t, enabled)
	enabled, err = SocketEnabled(ctx, 2, "127.0.0.1:8080")
	require.NoError(t, err)
	assert.True(t, enabled)

	assert.Error(t, SetSocketEnabled(ctx, 0, "127.0.0.1:8080", false))
	assert.Error(t, SetSocketEnabled(ctx, 1, "", false))
}

func TestMetaWithoutDatabase(t *testing.T) {
	withTestSettings(t)
	model.Use(nil)
	ctx := context.Background()

	_, err := SiteMetaFor(ctx, 1, "luci")
	assert.Error(t, err)
	assert.Error(t, SaveSiteMeta(ctx, 1, "luci", SiteMeta{}))
	_, err = SocketEnabled(ctx, 1, "127.0.0.1:8080")
	assert.Error(t, err)
	assert.Error(t, SetSocketEnabled(ctx, 1, "127.0.0.1:8080", false))
}
