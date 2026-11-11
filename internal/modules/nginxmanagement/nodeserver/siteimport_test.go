package nodeserver

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/0xJacky/Nginx-UI/model"
	"github.com/stretchr/testify/require"
)

// openSiteImportStore opens the fixture node database for the import tests.
func openSiteImportStore(t *testing.T) (*Store, *nodeFixture) {
	t.Helper()
	fixture := newNodeFixture(t)
	store, err := Open(fixture.storeConfig("7"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	return store, fixture
}

func TestImportSiteWritesFileAndRow(t *testing.T) {
	store, fixture := openSiteImportStore(t)
	ctx := context.Background()
	const content = "server {\n    listen 8080;\n    server_name imported.example;\n}\n"

	result, err := store.ImportSite(ctx, SiteImportParams{
		Name:        "imported.example",
		Content:     content,
		Enabled:     true,
		NamespaceID: 5,
		Description: "  imported from edge  ",
		SyncNodeID:  3,
	})
	require.NoError(t, err)
	require.True(t, result.OK)
	require.NotZero(t, result.Site.ID)
	require.Equal(t, "imported from edge", result.Site.Description)
	require.Equal(t, uint64(5), result.Site.NamespaceID)
	require.Empty(t, result.Site.ManagedBy)

	availablePath := filepath.Join(fixture.nginxDir, "sites-available", "imported.example")
	require.Equal(t, availablePath, result.Site.Path)
	written, err := os.ReadFile(availablePath)
	require.NoError(t, err)
	require.Equal(t, content, string(written))

	enabledPath := filepath.Join(fixture.nginxDir, "sites-enabled", "imported.example")
	target, err := os.Readlink(enabledPath)
	require.NoError(t, err)
	require.Equal(t, availablePath, target)

	var stored model.Site
	require.NoError(t, store.DB().Where("path = ?", availablePath).First(&stored).Error)
	require.Equal(t, result.Site.ID, stored.ID)
	require.Equal(t, uint64(5), stored.NamespaceID)
	require.Equal(t, "imported from edge", stored.Description)
	require.Equal(t, []uint64{3}, stored.SyncNodeIDs)

	// Importing the same file again keeps the row identity and does not add the
	// sync node twice.
	again, err := store.ImportSite(ctx, SiteImportParams{
		Name: "imported.example", Content: content, Enabled: true, SyncNodeID: 3,
	})
	require.NoError(t, err)
	require.Equal(t, result.Site.ID, again.Site.ID)
	require.NoError(t, store.DB().Where("path = ?", availablePath).First(&stored).Error)
	require.Equal(t, []uint64{3}, stored.SyncNodeIDs)
}

func TestImportSiteKeepsDisabledFile(t *testing.T) {
	store, fixture := openSiteImportStore(t)
	const content = "server {\n    listen 8081;\n}\n"

	result, err := store.ImportSite(context.Background(), SiteImportParams{
		Name: "disabled.example", Content: content,
	})
	require.NoError(t, err)
	require.True(t, result.OK)
	require.Equal(t, "disabled.example", filepath.Base(result.Site.Path))

	require.FileExists(t, filepath.Join(fixture.nginxDir, "sites-available", "disabled.example"))
	require.NoFileExists(t, filepath.Join(fixture.nginxDir, "sites-enabled", "disabled.example"))
}

func TestImportSiteAcceptsIdenticalFile(t *testing.T) {
	store, fixture := openSiteImportStore(t)
	availablePath := filepath.Join(fixture.nginxDir, "sites-available", "example.com")
	existing, err := os.ReadFile(availablePath)
	require.NoError(t, err)

	_, err = store.ImportSite(context.Background(), SiteImportParams{
		Name: "example.com", Content: string(existing), Enabled: true,
	})
	require.NoError(t, err)

	written, err := os.ReadFile(availablePath)
	require.NoError(t, err)
	require.Equal(t, existing, written, "an identical import does not rewrite different content")
}

func TestImportSiteRefusesDifferentExistingFile(t *testing.T) {
	store, fixture := openSiteImportStore(t)
	availablePath := filepath.Join(fixture.nginxDir, "sites-available", "example.com")
	before, err := os.ReadFile(availablePath)
	require.NoError(t, err)

	_, err = store.ImportSite(context.Background(), SiteImportParams{
		Name: "example.com", Content: "server { listen 9999; }\n",
	})
	require.ErrorIs(t, err, ErrSiteImportConflict)
	require.Equal(t, SiteImportErrorCode(err), CodeSiteImportConflict)

	after, err := os.ReadFile(availablePath)
	require.NoError(t, err)
	require.Equal(t, before, after, "a conflict leaves the existing file untouched")
}

func TestImportSiteRefusesIngressManagedRow(t *testing.T) {
	store, fixture := openSiteImportStore(t)
	availablePath := filepath.Join(fixture.nginxDir, "sites-available", "owned.example")
	require.NoError(t, store.DB().Create(&model.Site{
		Path: availablePath, ManagedBy: "ingress:demo",
	}).Error)

	_, err := store.ImportSite(context.Background(), SiteImportParams{
		Name: "owned.example", Content: "server { listen 80; }\n",
	})
	require.ErrorIs(t, err, ErrSiteManagedByIngress)
	require.Equal(t, CodeSiteManagedByIngress, SiteImportErrorCode(err))
	require.NoFileExists(t, availablePath)
}

func TestImportSiteRefusesUnsafeNameAndEmptyContent(t *testing.T) {
	store, _ := openSiteImportStore(t)
	ctx := context.Background()

	for _, name := range []string{"", " ", ".", "..", "a/b", `a\\b`, "../escape"} {
		t.Run("name "+name, func(t *testing.T) {
			_, err := store.ImportSite(ctx, SiteImportParams{Name: name, Content: "server {}"})
			require.ErrorIs(t, err, ErrSiteInvalidName)
			require.Equal(t, CodeSiteInvalidName, SiteImportErrorCode(err))
		})
	}

	_, err := store.ImportSite(ctx, SiteImportParams{Name: "empty.example", Content: " \n\t"})
	require.ErrorIs(t, err, ErrSiteInvalidContent)
	require.Equal(t, CodeSiteInvalidContent, SiteImportErrorCode(err))
}

func TestSiteInventoryListsFilesWithEnabledState(t *testing.T) {
	store, fixture := openSiteImportStore(t)
	require.NoError(t, os.WriteFile(
		filepath.Join(fixture.nginxDir, "sites-available", "disabled.example"),
		[]byte("server { listen 81; }\n"), 0o644,
	))

	result, err := store.SiteInventory(context.Background())
	require.NoError(t, err)
	require.True(t, result.OK)
	require.Len(t, result.Entries, 2)

	byName := make(map[string]SiteInventoryEntry, len(result.Entries))
	for _, entry := range result.Entries {
		byName[entry.Name] = entry
		require.Equal(t, "site", entry.Kind)
		require.Equal(t, filepath.Join(fixture.nginxDir, "sites-available", entry.Name), entry.Path)
	}
	require.True(t, byName["example.com"].Enabled, "the fixture symlink enables example.com")
	require.False(t, byName["disabled.example"].Enabled)
	require.Equal(t, "disabled.example", result.Entries[0].Name, "entries are sorted by name")
}

func TestSiteInventoryToleratesMissingDirectory(t *testing.T) {
	store, fixture := openSiteImportStore(t)
	require.NoError(t, os.RemoveAll(filepath.Join(fixture.nginxDir, "sites-available")))

	result, err := store.SiteInventory(context.Background())
	require.NoError(t, err)
	require.True(t, result.OK)
	require.NotNil(t, result.Entries)
	require.Empty(t, result.Entries)
}

func TestSiteImportErrorCodeOfPlainError(t *testing.T) {
	require.Empty(t, SiteImportErrorCode(nil))
	require.Empty(t, SiteImportErrorCode(errors.New("disk is full")))
}
