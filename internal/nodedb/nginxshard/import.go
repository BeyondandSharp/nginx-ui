package nginxshard

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"sort"
	"time"
)

// ImportRecords groups the node-owned record sets of one import. Every record
// must carry a valid uid; the legacy export assigns one with NewUID before it
// calls Import.
type ImportRecords struct {
	// Sites are the site records to import.
	Sites []Site
	// Streams are the stream records to import.
	Streams []Stream
	// AccessLists are the access list records to import.
	AccessLists []AccessList
	// UpstreamConfigs are the upstream config records to import.
	UpstreamConfigs []UpstreamConfig
}

// ImportReport counts what an Import call created, updated and skipped.
type ImportReport struct {
	// Created is the number of records inserted by this call.
	Created int
	// Updated is the number of existing records whose content changed.
	Updated int
	// Skipped is the number of existing records whose content was unchanged.
	Skipped int
}

// add records one import outcome.
func (r *ImportReport) add(outcome importOutcome) {
	switch outcome {
	case importCreated:
		r.Created++
	case importUpdated:
		r.Updated++
	case importSkipped:
		r.Skipped++
	}
}

// importOutcome is what happened to one imported record.
type importOutcome int

const (
	importSkipped importOutcome = iota
	importCreated
	importUpdated
)

// Import writes the records into the shard inside one immediate transaction.
// It is idempotent per uid: a missing uid is inserted, an existing record with
// identical content is skipped without touching its version or updated_at, and
// an existing record with different content is updated and gets a local version
// increment of one. Import never adopts the source version of an existing row;
// the node-local version stays monotonic. Explicit source timestamps are
// preserved on insert; otherwise the store time is used.
func (s *Store) Import(ctx context.Context, records ImportRecords) (ImportReport, error) {
	report := ImportReport{}
	now := s.nowTime()
	err := s.db.Tx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		for index := range records.Sites {
			outcome, err := s.importSite(ctx, tx, now, &records.Sites[index])
			if err != nil {
				return err
			}
			report.add(outcome)
		}
		for index := range records.Streams {
			outcome, err := s.importStream(ctx, tx, now, &records.Streams[index])
			if err != nil {
				return err
			}
			report.add(outcome)
		}
		for index := range records.AccessLists {
			outcome, err := s.importAccessList(ctx, tx, now, &records.AccessLists[index])
			if err != nil {
				return err
			}
			report.add(outcome)
		}
		for index := range records.UpstreamConfigs {
			outcome, err := s.importUpstreamConfig(ctx, tx, now, &records.UpstreamConfigs[index])
			if err != nil {
				return err
			}
			report.add(outcome)
		}
		return nil
	})
	if err != nil {
		return ImportReport{}, fmt.Errorf("nginxshard: import: %w", err)
	}
	return report, nil
}

// importTime returns the incoming timestamp when it is set, or fallback.
func importTime(incoming, fallback time.Time) time.Time {
	if incoming.IsZero() {
		return fallback
	}
	return incoming.UTC().Truncate(time.Second)
}

// importSite imports one site row.
func (s *Store) importSite(ctx context.Context, tx *sql.Tx, now time.Time, incoming *Site) (importOutcome, error) {
	uid, err := normalizeUID(incoming.UID)
	if err != nil {
		return importSkipped, err
	}
	incoming.UID = uid
	if err := validateSite(*incoming); err != nil {
		return importSkipped, err
	}
	site := *incoming
	site.NamespaceUID = normalizeNamespaceUID(site.NamespaceUID)
	site.SyncNodeIDs = normalizeNodeIDs(site.SyncNodeIDs)
	syncNodeIDs, err := marshalNodeIDs(site.SyncNodeIDs)
	if err != nil {
		return importSkipped, err
	}
	payload, err := marshalSitePayload(site)
	if err != nil {
		return importSkipped, err
	}
	existing, err := scanSite(tx.QueryRowContext(ctx,
		"SELECT "+siteColumns+" FROM sites WHERE uid = ?", uid))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if err := ensureSitePathFree(ctx, tx, site.Path, uid); err != nil {
			return importSkipped, err
		}
		version := site.Version
		if version == 0 {
			version = 1
		}
		createdAt := importTime(site.CreatedAt, now)
		updatedAt := importTime(site.UpdatedAt, createdAt)
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO sites (`+siteColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			site.UID, site.Path, site.NamespaceUID, boolInt(site.Advanced), boolInt(site.RemoteEnabled),
			site.ManagedBy, syncNodeIDs, payload, formatTime(createdAt), formatTime(updatedAt), version); err != nil {
			return importSkipped, fmt.Errorf("nginxshard: import site: %w", err)
		}
		return importCreated, nil
	case err != nil:
		return importSkipped, fmt.Errorf("nginxshard: read imported site: %w", err)
	}
	if sameSiteContent(existing, site) {
		return importSkipped, nil
	}
	if err := ensureSitePathFree(ctx, tx, site.Path, uid); err != nil {
		return importSkipped, err
	}
	updatedAt := importTime(site.UpdatedAt, now)
	if _, err := tx.ExecContext(ctx,
		`UPDATE sites SET path = ?, namespace_uid = ?, advanced = ?, remote_enabled = ?, managed_by = ?, sync_node_ids = ?, payload = ?, updated_at = ?, version = version + 1 WHERE uid = ?`,
		site.Path, site.NamespaceUID, boolInt(site.Advanced), boolInt(site.RemoteEnabled),
		site.ManagedBy, syncNodeIDs, payload, formatTime(updatedAt), uid); err != nil {
		return importSkipped, fmt.Errorf("nginxshard: update imported site: %w", err)
	}
	return importUpdated, nil
}

// importStream imports one stream row.
func (s *Store) importStream(ctx context.Context, tx *sql.Tx, now time.Time, incoming *Stream) (importOutcome, error) {
	uid, err := normalizeUID(incoming.UID)
	if err != nil {
		return importSkipped, err
	}
	incoming.UID = uid
	if err := validateStream(*incoming); err != nil {
		return importSkipped, err
	}
	stream := *incoming
	stream.NamespaceUID = normalizeNamespaceUID(stream.NamespaceUID)
	stream.SyncNodeIDs = normalizeNodeIDs(stream.SyncNodeIDs)
	syncNodeIDs, err := marshalNodeIDs(stream.SyncNodeIDs)
	if err != nil {
		return importSkipped, err
	}
	existing, err := scanStream(tx.QueryRowContext(ctx,
		"SELECT "+streamColumns+" FROM streams WHERE uid = ?", uid))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if err := ensureStreamPathFree(ctx, tx, stream.Path, uid); err != nil {
			return importSkipped, err
		}
		version := stream.Version
		if version == 0 {
			version = 1
		}
		createdAt := importTime(stream.CreatedAt, now)
		updatedAt := importTime(stream.UpdatedAt, createdAt)
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO streams (`+streamColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			stream.UID, stream.Path, stream.NamespaceUID, boolInt(stream.Advanced), boolInt(stream.RemoteEnabled),
			syncNodeIDs, emptyPayload, formatTime(createdAt), formatTime(updatedAt), version); err != nil {
			return importSkipped, fmt.Errorf("nginxshard: import stream: %w", err)
		}
		return importCreated, nil
	case err != nil:
		return importSkipped, fmt.Errorf("nginxshard: read imported stream: %w", err)
	}
	if sameStreamContent(existing, stream) {
		return importSkipped, nil
	}
	if err := ensureStreamPathFree(ctx, tx, stream.Path, uid); err != nil {
		return importSkipped, err
	}
	updatedAt := importTime(stream.UpdatedAt, now)
	if _, err := tx.ExecContext(ctx,
		`UPDATE streams SET path = ?, namespace_uid = ?, advanced = ?, remote_enabled = ?, sync_node_ids = ?, payload = ?, updated_at = ?, version = version + 1 WHERE uid = ?`,
		stream.Path, stream.NamespaceUID, boolInt(stream.Advanced), boolInt(stream.RemoteEnabled),
		syncNodeIDs, emptyPayload, formatTime(updatedAt), uid); err != nil {
		return importSkipped, fmt.Errorf("nginxshard: update imported stream: %w", err)
	}
	return importUpdated, nil
}

// importAccessList imports one access list row.
func (s *Store) importAccessList(ctx context.Context, tx *sql.Tx, now time.Time, incoming *AccessList) (importOutcome, error) {
	uid, err := normalizeUID(incoming.UID)
	if err != nil {
		return importSkipped, err
	}
	incoming.UID = uid
	if err := normalizeAccessList(incoming); err != nil {
		return importSkipped, err
	}
	list := *incoming
	payload, err := marshalAccessListPayload(list)
	if err != nil {
		return importSkipped, err
	}
	existing, err := scanAccessList(tx.QueryRowContext(ctx,
		"SELECT "+accessListColumns+" FROM access_lists WHERE uid = ?", uid))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if err := ensureAccessListSlugFree(ctx, tx, list.Slug, uid); err != nil {
			return importSkipped, err
		}
		version := list.Version
		if version == 0 {
			version = 1
		}
		createdAt := importTime(list.CreatedAt, now)
		updatedAt := importTime(list.UpdatedAt, createdAt)
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO access_lists (`+accessListColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			list.UID, list.Name, list.Slug, list.Fallback, payload,
			formatTime(createdAt), formatTime(updatedAt), version); err != nil {
			return importSkipped, fmt.Errorf("nginxshard: import access list: %w", err)
		}
		return importCreated, nil
	case err != nil:
		return importSkipped, fmt.Errorf("nginxshard: read imported access list: %w", err)
	}
	if sameAccessListContent(existing, list) {
		return importSkipped, nil
	}
	if err := ensureAccessListSlugFree(ctx, tx, list.Slug, uid); err != nil {
		return importSkipped, err
	}
	updatedAt := importTime(list.UpdatedAt, now)
	if _, err := tx.ExecContext(ctx,
		`UPDATE access_lists SET name = ?, slug = ?, fallback = ?, payload = ?, updated_at = ?, version = version + 1 WHERE uid = ?`,
		list.Name, list.Slug, list.Fallback, payload, formatTime(updatedAt), uid); err != nil {
		return importSkipped, fmt.Errorf("nginxshard: update imported access list: %w", err)
	}
	return importUpdated, nil
}

// importUpstreamConfig imports one upstream config row.
func (s *Store) importUpstreamConfig(ctx context.Context, tx *sql.Tx, now time.Time, incoming *UpstreamConfig) (importOutcome, error) {
	uid, err := normalizeUID(incoming.UID)
	if err != nil {
		return importSkipped, err
	}
	incoming.UID = uid
	if err := validateUpstreamConfig(*incoming); err != nil {
		return importSkipped, err
	}
	config := *incoming
	existing, err := scanUpstreamConfig(tx.QueryRowContext(ctx,
		"SELECT "+upstreamConfigColumns+" FROM upstream_configs WHERE uid = ?", uid))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if err := ensureUpstreamConfigSocketFree(ctx, tx, config.Socket, uid); err != nil {
			return importSkipped, err
		}
		version := config.Version
		if version == 0 {
			version = 1
		}
		createdAt := importTime(config.CreatedAt, now)
		updatedAt := importTime(config.UpdatedAt, createdAt)
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO upstream_configs (`+upstreamConfigColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			config.UID, config.Socket, boolInt(config.Enabled), emptyPayload,
			formatTime(createdAt), formatTime(updatedAt), version); err != nil {
			return importSkipped, fmt.Errorf("nginxshard: import upstream config: %w", err)
		}
		return importCreated, nil
	case err != nil:
		return importSkipped, fmt.Errorf("nginxshard: read imported upstream config: %w", err)
	}
	if sameUpstreamConfigContent(existing, config) {
		return importSkipped, nil
	}
	if err := ensureUpstreamConfigSocketFree(ctx, tx, config.Socket, uid); err != nil {
		return importSkipped, err
	}
	updatedAt := importTime(config.UpdatedAt, now)
	if _, err := tx.ExecContext(ctx,
		`UPDATE upstream_configs SET socket = ?, enabled = ?, payload = ?, updated_at = ?, version = version + 1 WHERE uid = ?`,
		config.Socket, boolInt(config.Enabled), emptyPayload, formatTime(updatedAt), uid); err != nil {
		return importSkipped, fmt.Errorf("nginxshard: update imported upstream config: %w", err)
	}
	return importUpdated, nil
}

// sameSiteContent compares the node-owned fields of two site records.
func sameSiteContent(a, b Site) bool {
	return a.Path == b.Path && a.NamespaceUID == b.NamespaceUID &&
		a.Description == b.Description && a.Advanced == b.Advanced &&
		a.RemoteEnabled == b.RemoteEnabled && a.ManagedBy == b.ManagedBy &&
		slices.Equal(a.SyncNodeIDs, b.SyncNodeIDs)
}

// sameStreamContent compares the node-owned fields of two stream records.
func sameStreamContent(a, b Stream) bool {
	return a.Path == b.Path && a.NamespaceUID == b.NamespaceUID &&
		a.Advanced == b.Advanced && a.RemoteEnabled == b.RemoteEnabled &&
		slices.Equal(a.SyncNodeIDs, b.SyncNodeIDs)
}

// sameAccessListContent compares the node-owned fields of two access lists.
func sameAccessListContent(a, b AccessList) bool {
	return a.Name == b.Name && a.Slug == b.Slug && a.Fallback == b.Fallback &&
		slices.Equal(a.Rules, b.Rules)
}

// sameUpstreamConfigContent compares the node-owned fields of two upstream
// configs.
func sameUpstreamConfigContent(a, b UpstreamConfig) bool {
	return a.Socket == b.Socket && a.Enabled == b.Enabled
}

// VerifyReport describes the persisted shard for a migration diff. Counts and
// Records are keyed by table name; Records maps every uid to its deterministic
// content hash; Hashes maps every table to a SHA-256 over its sorted uid/hash
// pairs.
type VerifyReport struct {
	// Counts is the number of rows per table.
	Counts map[string]int64
	// Hashes is the deterministic aggregate hash per table.
	Hashes map[string]string
	// Records is the deterministic content hash per record uid, per table.
	Records map[string]map[string]string
}

// Verify reads the whole shard in one read transaction and reports its counts,
// per-record content hashes and per-table aggregate hashes. Because the hashes
// exclude node-local versions and timestamps, a shard and an export of the same
// logical records produce the same values.
func (s *Store) Verify(ctx context.Context) (VerifyReport, error) {
	report := VerifyReport{
		Counts:  make(map[string]int64),
		Hashes:  make(map[string]string),
		Records: make(map[string]map[string]string),
	}
	err := s.db.ReadTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		records, err := verifySites(ctx, tx)
		if err != nil {
			return err
		}
		report.Records[TableSites] = records
		report.Counts[TableSites] = int64(len(records))
		report.Hashes[TableSites] = aggregateHashes(TableSites, records)

		records, err = verifyStreams(ctx, tx)
		if err != nil {
			return err
		}
		report.Records[TableStreams] = records
		report.Counts[TableStreams] = int64(len(records))
		report.Hashes[TableStreams] = aggregateHashes(TableStreams, records)

		records, err = verifyAccessLists(ctx, tx)
		if err != nil {
			return err
		}
		report.Records[TableAccessLists] = records
		report.Counts[TableAccessLists] = int64(len(records))
		report.Hashes[TableAccessLists] = aggregateHashes(TableAccessLists, records)

		records, err = verifyUpstreamConfigs(ctx, tx)
		if err != nil {
			return err
		}
		report.Records[TableUpstreamConfigs] = records
		report.Counts[TableUpstreamConfigs] = int64(len(records))
		report.Hashes[TableUpstreamConfigs] = aggregateHashes(TableUpstreamConfigs, records)
		return nil
	})
	if err != nil {
		return VerifyReport{}, fmt.Errorf("nginxshard: verify: %w", err)
	}
	return report, nil
}

// verifySites returns the content hash of every site, keyed by uid.
func verifySites(ctx context.Context, tx *sql.Tx) (map[string]string, error) {
	rows, err := tx.QueryContext(ctx, "SELECT "+siteColumns+" FROM sites ORDER BY uid ASC")
	if err != nil {
		return nil, fmt.Errorf("nginxshard: verify sites: %w", err)
	}
	defer rows.Close()
	records := make(map[string]string)
	for rows.Next() {
		site, err := scanSite(rows)
		if err != nil {
			return nil, fmt.Errorf("nginxshard: verify sites: %w", err)
		}
		hash, err := site.Hash()
		if err != nil {
			return nil, err
		}
		records[site.UID] = hash
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("nginxshard: verify sites: %w", err)
	}
	return records, nil
}

// verifyStreams returns the content hash of every stream, keyed by uid.
func verifyStreams(ctx context.Context, tx *sql.Tx) (map[string]string, error) {
	rows, err := tx.QueryContext(ctx, "SELECT "+streamColumns+" FROM streams ORDER BY uid ASC")
	if err != nil {
		return nil, fmt.Errorf("nginxshard: verify streams: %w", err)
	}
	defer rows.Close()
	records := make(map[string]string)
	for rows.Next() {
		stream, err := scanStream(rows)
		if err != nil {
			return nil, fmt.Errorf("nginxshard: verify streams: %w", err)
		}
		hash, err := stream.Hash()
		if err != nil {
			return nil, err
		}
		records[stream.UID] = hash
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("nginxshard: verify streams: %w", err)
	}
	return records, nil
}

// verifyAccessLists returns the content hash of every access list, keyed by
// uid.
func verifyAccessLists(ctx context.Context, tx *sql.Tx) (map[string]string, error) {
	rows, err := tx.QueryContext(ctx, "SELECT "+accessListColumns+" FROM access_lists ORDER BY uid ASC")
	if err != nil {
		return nil, fmt.Errorf("nginxshard: verify access lists: %w", err)
	}
	defer rows.Close()
	records := make(map[string]string)
	for rows.Next() {
		list, err := scanAccessList(rows)
		if err != nil {
			return nil, fmt.Errorf("nginxshard: verify access lists: %w", err)
		}
		hash, err := list.Hash()
		if err != nil {
			return nil, err
		}
		records[list.UID] = hash
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("nginxshard: verify access lists: %w", err)
	}
	return records, nil
}

// verifyUpstreamConfigs returns the content hash of every upstream config,
// keyed by uid.
func verifyUpstreamConfigs(ctx context.Context, tx *sql.Tx) (map[string]string, error) {
	rows, err := tx.QueryContext(ctx, "SELECT "+upstreamConfigColumns+" FROM upstream_configs ORDER BY uid ASC")
	if err != nil {
		return nil, fmt.Errorf("nginxshard: verify upstream configs: %w", err)
	}
	defer rows.Close()
	records := make(map[string]string)
	for rows.Next() {
		config, err := scanUpstreamConfig(rows)
		if err != nil {
			return nil, fmt.Errorf("nginxshard: verify upstream configs: %w", err)
		}
		hash, err := config.Hash()
		if err != nil {
			return nil, err
		}
		records[config.UID] = hash
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("nginxshard: verify upstream configs: %w", err)
	}
	return records, nil
}

// aggregateHashes returns a deterministic SHA-256 over a table's sorted
// uid/hash pairs.
func aggregateHashes(table string, records map[string]string) string {
	uids := make([]string, 0, len(records))
	for uid := range records {
		uids = append(uids, uid)
	}
	sort.Strings(uids)
	hash := sha256.New()
	writeHashField := func(value string) {
		_, _ = hash.Write([]byte(value))
		_, _ = hash.Write([]byte{0})
	}
	writeHashField(table)
	for _, uid := range uids {
		writeHashField(uid)
		writeHashField(records[uid])
	}
	return hex.EncodeToString(hash.Sum(nil))
}
