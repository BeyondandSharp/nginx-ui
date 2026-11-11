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

// accessListImportContent is a rendered access list as the controller parses
// and forwards it.
const accessListImportContent = "# Managed by Nginx UI: access list \"Office\" (office).\n" +
	"# Changes made to this file are overwritten when the list is saved in Nginx UI.\n" +
	"allow 10.0.0.0/8; # LAN\n" +
	"deny all;\n"

// accessListImportRules is the normalized rule set of the rendered content.
var accessListImportRules = []model.AccessRule{{
	Type: model.AccessRuleAllow, Value: "10.0.0.0/8", Note: "LAN",
}}

func TestImportSnippetWritesFile(t *testing.T) {
	store, fixture := openSiteImportStore(t)
	ctx := context.Background()
	const name = "imported.conf"
	const content = "# imported snippet\n"
	// A missing snippets directory is created by the import.
	require.NoError(t, os.RemoveAll(filepath.Join(fixture.nginxDir, "snippets")))
	path := filepath.Join(fixture.nginxDir, "snippets", name)

	result, err := store.ImportSnippet(ctx, SnippetImportParams{Name: name, Content: content})
	require.NoError(t, err)
	require.True(t, result.OK)
	require.Equal(t, name, result.Name)

	written, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, content, string(written))
	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o644), info.Mode().Perm())

	// An identical file may be imported again without a conflict.
	again, err := store.ImportSnippet(ctx, SnippetImportParams{Name: name, Content: content})
	require.NoError(t, err)
	require.Equal(t, result, again)
}

func TestImportSnippetRefusesConflictsAndInvalidInput(t *testing.T) {
	store, fixture := openSiteImportStore(t)
	ctx := context.Background()

	_, err := store.ImportSnippet(ctx, SnippetImportParams{
		Name: "example.conf", Content: "# a different snippet\n",
	})
	require.ErrorIs(t, err, ErrSnippetImportConflict)
	require.Equal(t, CodeSnippetImportConflict, SnippetImportErrorCode(err))
	unchanged, readErr := os.ReadFile(filepath.Join(fixture.nginxDir, "snippets", "example.conf"))
	require.NoError(t, readErr)
	require.Equal(t, "# example snippet\n", string(unchanged))

	for _, name := range []string{"", " ", ".", "..", "a/b", `a\\b`, "../escape"} {
		t.Run("name "+name, func(t *testing.T) {
			_, err := store.ImportSnippet(ctx, SnippetImportParams{Name: name, Content: "# x\n"})
			require.ErrorIs(t, err, ErrSnippetInvalidName)
			require.Equal(t, CodeSnippetInvalidName, SnippetImportErrorCode(err))
		})
	}

	_, err = store.ImportSnippet(ctx, SnippetImportParams{Name: "empty.conf", Content: " \n\t"})
	require.ErrorIs(t, err, ErrSnippetInvalidContent)
	require.Equal(t, CodeSnippetInvalidContent, SnippetImportErrorCode(err))
}

func TestImportStreamWritesFileAndRow(t *testing.T) {
	store, fixture := openSiteImportStore(t)
	ctx := context.Background()
	const name = "imported.conf"
	const content = "server {\n    listen 9100;\n}\n"
	availablePath := filepath.Join(fixture.nginxDir, "streams-available", name)
	enabledPath := filepath.Join(fixture.nginxDir, "streams-enabled", name)

	result, err := store.ImportStream(ctx, StreamImportParams{
		Name:        name,
		Content:     content,
		Enabled:     true,
		NamespaceID: 5,
		SyncNodeID:  3,
	})
	require.NoError(t, err)
	require.True(t, result.OK)
	require.NotZero(t, result.Stream.ID)
	require.Equal(t, availablePath, result.Stream.Path)
	require.Equal(t, uint64(5), result.Stream.NamespaceID)

	written, err := os.ReadFile(availablePath)
	require.NoError(t, err)
	require.Equal(t, content, string(written))
	target, err := os.Readlink(enabledPath)
	require.NoError(t, err)
	require.Equal(t, availablePath, target)

	var stored model.Stream
	require.NoError(t, store.DB().Where("path = ?", availablePath).First(&stored).Error)
	require.Equal(t, result.Stream.ID, stored.ID)
	require.Equal(t, uint64(5), stored.NamespaceID)
	require.Equal(t, []uint64{3}, stored.SyncNodeIDs)

	// Importing the same stream again keeps the row identity and does not add
	// the sync node twice.
	again, err := store.ImportStream(ctx, StreamImportParams{
		Name: name, Content: content, Enabled: true, NamespaceID: 5, SyncNodeID: 3,
	})
	require.NoError(t, err)
	require.Equal(t, result.Stream.ID, again.Stream.ID)
	require.NoError(t, store.DB().Where("path = ?", availablePath).First(&stored).Error)
	require.Equal(t, []uint64{3}, stored.SyncNodeIDs)
}

func TestImportStreamRefusesConflictsAndInvalidInput(t *testing.T) {
	store, fixture := openSiteImportStore(t)
	ctx := context.Background()

	_, err := store.ImportStream(ctx, StreamImportParams{
		Name: "app.conf", Content: "server { listen 9999; }\n",
	})
	require.ErrorIs(t, err, ErrStreamImportConflict)
	require.Equal(t, CodeStreamImportConflict, StreamImportErrorCode(err))
	unchanged, readErr := os.ReadFile(filepath.Join(fixture.nginxDir, "streams-available", "app.conf"))
	require.NoError(t, readErr)
	require.Contains(t, string(unchanged), "listen 9000")

	for _, name := range []string{"", ".", "..", "a/b"} {
		t.Run("name "+name, func(t *testing.T) {
			_, err := store.ImportStream(ctx, StreamImportParams{Name: name, Content: "server {}\n"})
			require.ErrorIs(t, err, ErrStreamInvalidName)
			require.Equal(t, CodeStreamInvalidName, StreamImportErrorCode(err))
		})
	}

	_, err = store.ImportStream(ctx, StreamImportParams{Name: "empty.conf", Content: "\n\t"})
	require.ErrorIs(t, err, ErrStreamInvalidContent)
	require.Equal(t, CodeStreamInvalidContent, StreamImportErrorCode(err))
	require.NoFileExists(t, filepath.Join(fixture.nginxDir, "streams-available", "empty.conf"))
}

func TestImportAccessListWritesFileAndRow(t *testing.T) {
	store, fixture := openSiteImportStore(t)
	ctx := context.Background()
	params := AccessListImportParams{
		Slug:     "office",
		Content:  accessListImportContent,
		Name:     "Office",
		Fallback: model.AccessFallbackDeny,
		Rules:    accessListImportRules,
	}
	// A missing access-list directory is created by the import.
	require.NoError(t, os.RemoveAll(filepath.Join(fixture.nginxDir, "nginx-ui", "access")))
	path := filepath.Join(fixture.nginxDir, "nginx-ui", "access", "office.conf")

	result, err := store.ImportAccessList(ctx, params)
	require.NoError(t, err)
	require.True(t, result.OK)
	require.NotZero(t, result.AccessList.ID)
	require.Equal(t, "Office", result.AccessList.Name)
	require.Equal(t, "office", result.AccessList.Slug)
	require.Equal(t, model.AccessFallbackDeny, result.AccessList.Fallback)
	require.Equal(t, accessListImportRules, result.AccessList.Rules)

	written, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, accessListImportContent, string(written))
	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o644), info.Mode().Perm())

	var stored model.AccessList
	require.NoError(t, store.DB().Where("slug = ?", "office").First(&stored).Error)
	require.Equal(t, result.AccessList.ID, stored.ID)
	require.Equal(t, "Office", stored.Name)
	require.Equal(t, accessListImportRules, stored.Rules)

	// Re-importing the identical row and file keeps the row identity.
	again, err := store.ImportAccessList(ctx, params)
	require.NoError(t, err)
	require.Equal(t, result.AccessList.ID, again.AccessList.ID)
	require.NoError(t, store.DB().Where("slug = ?", "office").First(&stored).Error)
	require.Equal(t, result.AccessList.ID, stored.ID)
}

func TestImportAccessListRefusesConflicts(t *testing.T) {
	store, _ := openSiteImportStore(t)
	ctx := context.Background()

	first := AccessListImportParams{
		Slug: "office", Content: accessListImportContent, Name: "Office",
		Fallback: model.AccessFallbackDeny, Rules: accessListImportRules,
	}
	_, err := store.ImportAccessList(ctx, first)
	require.NoError(t, err)

	// A row with the same slug but other content is a conflict.
	conflictingRow := first
	conflictingRow.Name = "Other Office"
	_, err = store.ImportAccessList(ctx, conflictingRow)
	require.ErrorIs(t, err, ErrAccessListImportConflict)
	require.Equal(t, CodeAccessListImportConflict, AccessListImportErrorCode(err))

	// A file that exists with different content is a conflict even when no row
	// uses the slug yet.
	fileOnly := AccessListImportParams{
		Slug: "file-only", Content: accessListImportContent, Name: "File Only",
		Fallback: model.AccessFallbackDeny, Rules: accessListImportRules,
	}
	_, err = store.ImportAccessList(ctx, fileOnly)
	require.NoError(t, err)
	changedFile := fileOnly
	changedFile.Content = accessListImportContent + "deny 192.0.2.1;\n"
	_, err = store.ImportAccessList(ctx, changedFile)
	require.ErrorIs(t, err, ErrAccessListImportConflict)
}

func TestImportAccessListRefusesInvalidInput(t *testing.T) {
	store, _ := openSiteImportStore(t)
	ctx := context.Background()

	_, err := store.ImportAccessList(ctx, AccessListImportParams{
		Slug: "Not A Slug", Content: accessListImportContent,
	})
	require.ErrorIs(t, err, ErrAccessListInvalidSlug)
	require.Equal(t, CodeAccessListInvalidSlug, AccessListImportErrorCode(err))

	_, err = store.ImportAccessList(ctx, AccessListImportParams{
		Slug: "office", Content: " \n",
	})
	require.ErrorIs(t, err, ErrAccessListInvalidContent)
	require.Equal(t, CodeAccessListInvalidContent, AccessListImportErrorCode(err))
}

func TestResourceImportErrorCodeOfPlainError(t *testing.T) {
	plain := errors.New("disk is full")
	require.Empty(t, SnippetImportErrorCode(nil))
	require.Empty(t, SnippetImportErrorCode(plain))
	require.Empty(t, StreamImportErrorCode(nil))
	require.Empty(t, StreamImportErrorCode(plain))
	require.Empty(t, AccessListImportErrorCode(nil))
	require.Empty(t, AccessListImportErrorCode(plain))
}
