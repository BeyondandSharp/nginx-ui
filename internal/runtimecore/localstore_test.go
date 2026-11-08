package runtimecore

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/stretchr/testify/require"
)

func TestLocalStoreJournalMigrationAndPersistence(t *testing.T) {
	dir := t.TempDir()
	legacy := agentapi.Journal{Entries: []agentapi.ApplyRecord{
		{At: time.Unix(1, 0).UTC(), State: "ok", Files: []agentapi.FileState{{Path: "/etc/nginx/a", SHA256: "aa", Size: 1}}},
		{At: time.Unix(2, 0).UTC(), State: "ok"},
	}}
	content, err := json.Marshal(legacy)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, journalFileName), content, 0o600))

	store, err := openLocalStore(dir)
	require.NoError(t, err)
	journal, err := store.Journal()
	require.NoError(t, err)
	require.Len(t, journal.Entries, 2)
	require.Equal(t, "aa", journal.Entries[0].Files[0].SHA256)
	_, err = os.Stat(filepath.Join(dir, journalFileName+".migrated"))
	require.NoError(t, err)

	require.NoError(t, store.AppendJournal(agentapi.ApplyRecord{At: time.Unix(3, 0).UTC(), State: "ok"}, 2))
	journal, err = store.Journal()
	require.NoError(t, err)
	require.Len(t, journal.Entries, 2)
	require.Equal(t, time.Unix(3, 0).UTC(), journal.Entries[1].At)

	require.NoError(t, store.RecordApplied([]agentapi.FileState{{Path: "/etc/nginx/b", SHA256: "bb", Size: 2}}, time.Unix(4, 0).UTC(), "site"))
	files, err := store.AppliedFiles()
	require.NoError(t, err)
	require.Len(t, files, 1)
	require.Equal(t, "bb", files[0].SHA256)

	require.NoError(t, store.ReplaceInventory([]agentapi.InventoryEntry{{Name: "a", Path: "/etc/nginx/a", Kind: "site", Enabled: true}}))
	inventory, err := store.Inventory()
	require.NoError(t, err)
	require.Len(t, inventory, 1)
	require.True(t, inventory[0].Enabled)

	require.NoError(t, store.SetState("site/a", "rev-1"))
	value, err := store.State("site/a")
	require.NoError(t, err)
	require.Equal(t, "rev-1", value)

	require.NoError(t, store.Close())
	store, err = openLocalStore(dir)
	require.NoError(t, err)
	defer store.Close()
	journal, err = store.Journal()
	require.NoError(t, err)
	require.Len(t, journal.Entries, 2)
}
