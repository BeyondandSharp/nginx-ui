package backup

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/nginx"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/google/uuid"
	sqlite3 "github.com/mattn/go-sqlite3"
	"github.com/uozi-tech/cosy"
	"gorm.io/gorm"
)

var (
	ErrImportSourcePathRequired = e.New(4951, "Backup database path is required")
	ErrImportOpenSource         = e.New(4952, "Failed to open backup database: {0}")
	ErrImportReadSource         = e.New(4953, "Failed to read backup database: {0}")
	ErrImportControllerDatabase = e.New(4954, "Controller database is not initialized")
	ErrImportWrite              = e.New(4955, "Failed to import backup records: {0}")
)

// ImportOptions selects the extracted backup data an import reads.
type ImportOptions struct {
	// DatabasePath is the backup's decrypted database.db.
	DatabasePath string
	// NginxDir is the extracted nginx tree of the backup. It is the source of
	// the certificate files of imported certs rows. An empty value skips the
	// certificate file copy.
	NginxDir string
}

// ImportTableResult reports the outcome of one table.
type ImportTableResult struct {
	Table    string   `json:"table"`
	Inserted int      `json:"inserted"`
	Skipped  int      `json:"skipped"`
	Failed   int      `json:"failed"`
	Notes    []string `json:"notes"` // Skip/failure reasons, at most 50 per table.
}

// ImportCertFiles reports the certificate file copy outcomes. Paths are the
// destinations under the controller nginx configuration directory, except the
// failed entries which also name the source path and the reason.
type ImportCertFiles struct {
	Copied  []string `json:"copied"`
	Skipped []string `json:"skipped"` // The destination exists, nothing was overwritten.
	Failed  []string `json:"failed"`
}

// ImportResult reports what an import did.
type ImportResult struct {
	Tables         []ImportTableResult `json:"tables"`
	ClearedColumns []string            `json:"cleared_columns"` // "table.column"
	CertFiles      ImportCertFiles     `json:"cert_files"`
}

const importNotesLimit = 50

// importExcludedTables are never copied. They either are SQLite internals or
// belong to the source instance itself: sessions, node pairing, plugin state
// and scheduled backups must not be taken over from another instance.
//
// Tables with a foreign key that points at an excluded table are excluded by
// the closure in importTableOrder.
var importExcludedTables = map[string]bool{
	"migrations":                  true,
	"sqlite_sequence":             true,
	"auth_tokens":                 true,
	"ban_ips":                     true,
	"passkeys":                    true,
	"mcp_service_tokens":          true,
	"nodes":                       true,
	"node_credentials":            true,
	"node_controller_credentials": true,
	"auto_backups":                true,
	"plugins":                     true,
	"plugin_kvs":                  true,
}

// importForeignKeyDefinition is one column that references the primary key of another
// table. The 2.9.5 backup database declares no SQLite foreign keys, so this
// static table derived from the model definitions in model/ is the only
// dependency and remapping source.
//
// The table intentionally lists no reference to nodes from an importable table
// (certs.delegated_node_id): certs are part of the import, and a certificate of
// a delegated node keeps its (target-only) columns at their defaults. References
// that only make sense on the source instance are cleared, see
// importInstanceBoundColumns.
var importForeignKeys = []importForeignKeyDefinition{
	// Agent metadata is keyed by a controller node id, so it is excluded by
	// the exclusion closure below.
	{table: "agent_site_meta", column: "node_id", parent: "nodes"},
	{table: "agent_upstream_sockets", column: "node_id", parent: "nodes"},

	{table: "certs", column: "dns_credential_id", parent: "dns_credentials"},
	{table: "certs", column: "acme_user_id", parent: "acme_users"},
	{table: "dns_domains", column: "dns_credential_id", parent: "dns_credentials"},
	{table: "sites", column: "namespace_id", parent: "namespaces"},
	{table: "sites", column: "dns_domain_id", parent: "dns_domains"},
	{table: "streams", column: "namespace_id", parent: "namespaces"},
	{table: "ingresses", column: "namespace_id", parent: "namespaces"},
	{table: "site_configs", column: "site_id", parent: "sites"},
	{table: "cert_deploy_targets", column: "cert_id", parent: "certs"},
	{table: "cert_deployments", column: "target_id", parent: "cert_deploy_targets"},
	{table: "cert_deployments", column: "cert_id", parent: "certs"},
}

type importForeignKeyDefinition struct {
	table  string
	column string
	parent string
}

// importNaturalKeys are the identity columns that decide whether a source row
// already exists on the controller even though the table has no matching unique
// index (or no unique index at all). An empty list means the table is an
// append-only log, so every source row is inserted.
//
// The comparison is case-insensitive for every text column.
var importNaturalKeys = map[string][][]string{
	"users":                    {{"name"}},
	"certs":                    {{"name"}},
	"sites":                    {{"path"}},
	"streams":                  {{"path"}},
	"site_configs":             {{"site_key", "host"}},
	"site_health_alert_states": {{"site_key"}},
	"config_backups":           {{"filepath"}},
	"configs":                  {{"name", "filepath"}},
	"acme_users":               {{"email", "ca_dir"}},
	"dns_credentials":          {{"name"}},
	"dns_domains":              {{"domain", "dns_credential_id"}},
	"namespaces":               {{"name"}},
	"access_lists":             {{"slug"}},
	"ingresses":                {{"name"}},
	"llm_models":               {{"name"}},
	"llm_sessions":             {{"session_id"}},
	"upstream_configs":         {{"socket"}},
	"nginx_log_indices":        {{"path"}},
	"external_notifies":        {{"type", "description", "language"}},
	"cert_deploy_targets":      {{"name", "kind"}},
	"blocklist_sources":        {{"name", "kind"}},
	"upstream_discoveries":     {{"upstream_name", "kind", "service"}},
}

// importInstanceBoundColumns extend portableCredentialColumns with columns that
// point at the source instance instead of carrying portable data. Every one of
// them is set to NULL on inserted rows, whatever the trust level of the backup,
// because the value cannot be interpreted on the controller.
var importInstanceBoundColumns = []portableCredentialColumn{
	// Delegated certificate state: it names the source node and files there.
	{table: "certs", column: "delegated_node_id"},
	{table: "certs", column: "delegated_config_name"},
	{table: "certs", column: "remote_ssl_certificate_path"},
	{table: "certs", column: "remote_ssl_certificate_key_path"},
	// Encrypted at rest with the source instance key, like the portable
	// credentials. The excluded auto_backups.storage_config and
	// plugins.settings are never imported.
	{table: "blocklist_sources", column: "config"},
	{table: "cert_deploy_targets", column: "config"},
	{table: "site_configs", column: "probe_config"},
	{table: "upstream_discoveries", column: "config"},
}

// importJSONReferenceDefinition is one JSON column that contains ids of other
// tables. The 2.9.5 database stores ids inside serialized JSON columns, so a
// plain column remap would leave them pointing at whatever controller row
// happens to have the same id.
//
// access_lists.rules is a self reference: it is remapped in a second pass after
// the whole table is imported, and an inserted row with an unresolvable ref is
// deleted again. The ingress ids are remapped before the row is inserted and an
// unresolvable reference fails that row.
//
// sites.dns_records ids are DNS provider record ids (strings), not row ids, so
// they need no remap.
var importJSONReferenceDefinitions = []importJSONReferenceDefinition{
	{table: "access_lists", column: "rules", keys: map[string]string{"ref_id": "access_lists"}, deferred: true},
	{table: "ingresses", column: "spec", keys: map[string]string{
		"cert_id":           "certs",
		"dns_credential_id": "dns_credentials",
		"acme_user_id":      "acme_users",
	}},
	{table: "ingresses", column: "status", keys: map[string]string{"cert_id": "certs"}},
}

type importJSONReferenceDefinition struct {
	table    string
	column   string
	keys     map[string]string // JSON key -> parent table
	deferred bool
}

// importAdditionalTableDependencies lists parent tables a table needs without a
// plain column foreign key. site_configs.health_check_alert stores the ids of
// external_notifies, so those rows must be imported first.
var importAdditionalTableDependencies = map[string][]string{
	"site_configs": {"external_notifies"},
}

// importSyncNodeIDsColumn is emptied on every inserted row: node ids of the
// source instance mean nothing on the controller.
const importSyncNodeIDsColumn = "sync_node_ids"

// Import copies the records of a backup database into the controller database
// in one transaction. It never overwrites an existing row.
//
// The source database is read over its own read-only connection. Only tables
// and columns that exist on both sides are copied. A row is inserted with a new
// primary key; the old to new mapping is kept so the foreign keys of child rows
// follow their parent, including a parent that was skipped because the
// controller already has an equivalent row.
//
// Row level problems (a missing parent, a conflict, a required target column
// without a source column, an insert constraint) are counted per table and do
// not abort the import. Infrastructure problems, such as an unreadable source
// table or a failing insert that is not a constraint violation, roll the whole
// transaction back and return an error.
//
// Ids embedded in serialized JSON columns are remapped too: the access list
// refs in a second pass after their table, the ingress certificate and
// credential ids before the inserted row. A JSON reference that cannot be
// resolved fails the row, except an access list row, which is deleted again.
//
// Certificate files are copied after the transaction commits, add only. A file
// that already exists on the controller is reported as skipped and is never
// overwritten. Paths that resolve below the backup ssl/ directory are rewritten
// on the inserted certs row to the controller location.
func Import(options ImportOptions) (ImportResult, error) {
	result := ImportResult{
		Tables:         make([]ImportTableResult, 0),
		ClearedColumns: make([]string, 0),
		CertFiles: ImportCertFiles{
			Copied:  make([]string, 0),
			Skipped: make([]string, 0),
			Failed:  make([]string, 0),
		},
	}

	if strings.TrimSpace(options.DatabasePath) == "" {
		return result, ErrImportSourcePathRequired
	}

	source, err := openImportSourceDatabase(options.DatabasePath)
	if err != nil {
		return result, cosy.WrapErrorWithParams(ErrImportOpenSource, err.Error())
	}
	defer source.Close()

	sourceSchema, err := readImportSourceSchema(source)
	if err != nil {
		return result, cosy.WrapErrorWithParams(ErrImportReadSource, err.Error())
	}

	database := model.UseDB()
	if database == nil {
		return result, ErrImportControllerDatabase
	}

	run := &importRun{
		idMaps:         make(map[string]map[int64]uint64),
		sourceIDs:      make(map[string]map[int64]bool),
		clearedColumns: make(map[string]bool),
		tableResults:   make([]ImportTableResult, 0, len(sourceSchema.tables)),
	}
	if len(options.NginxDir) != 0 {
		run.recordCertificates = true
		if root, rootErr := os.OpenRoot(options.NginxDir); rootErr == nil {
			run.nginxRoot = root
			defer root.Close()
			// Only rewrite the stored paths when the controller nginx tree is
			// usable too; otherwise the copy stage reports the failures.
			if confDir := nginx.GetConfPath(); strings.TrimSpace(confDir) != "" {
				if destinationRoot, destinationErr := os.OpenRoot(confDir); destinationErr == nil {
					_ = destinationRoot.Close()
					run.confDir = confDir
				}
			}
		}
	}

	err = database.Transaction(func(tx *gorm.DB) error {
		targetSchema, err := readImportTargetSchema(tx)
		if err != nil {
			return err
		}

		order := importTableOrder(sourceSchema, targetSchema)
		run.processed = make(map[string]bool, len(order))
		for _, table := range order {
			run.processed[table] = true
			if targetSchema[table].hasIntegerPrimaryKey() {
				run.idMaps[table] = make(map[int64]uint64)
				run.sourceIDs[table] = make(map[int64]bool)
			}
		}

		run.tx = tx
		for _, table := range order {
			if err := run.importTable(source, sourceSchema.tables[table], targetSchema[table]); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return ImportResult{}, cosy.WrapErrorWithParams(ErrImportWrite, err.Error())
	}

	result.Tables = run.tableResults
	result.ClearedColumns = run.clearedColumnList()
	if len(options.NginxDir) != 0 && len(run.certificateRows) != 0 {
		result.CertFiles = importCertificateFiles(options.NginxDir, run.certificateRows)
	}
	return result, nil
}

// importSourceSchema is the table and column inventory of the backup database.
type importSourceSchema struct {
	tables map[string]*importSourceTable
}

type importSourceTable struct {
	name    string
	columns []string
}

// importTargetSchema is the table inventory of the controller database.
type importTargetSchema map[string]*importTargetTable

type importTargetTable struct {
	name          string
	columns       []importColumn
	columnByName  map[string]importColumn
	uniqueIndexes [][]string
}

type importColumn struct {
	name       string
	columnType string
	notNull    bool
	hasDefault bool
	primaryKey bool
}

func (t *importTargetTable) primaryKeyColumns() []importColumn {
	primaryKey := make([]importColumn, 0, 1)
	for _, column := range t.columns {
		if column.primaryKey {
			primaryKey = append(primaryKey, column)
		}
	}
	return primaryKey
}

func (t *importTargetTable) hasIntegerPrimaryKey() bool {
	primaryKey := t.primaryKeyColumns()
	return len(primaryKey) == 1 && importIsIntegerColumn(primaryKey[0].columnType)
}

// importRun carries the state shared by every table of one transaction.
type importRun struct {
	tx              *gorm.DB
	processed       map[string]bool
	idMaps          map[string]map[int64]uint64
	sourceIDs       map[string]map[int64]bool
	clearedColumns  map[string]bool
	tableResults    []ImportTableResult
	certificateRows []importCertificateRow
	accessLists     []importAccessListRow
	// nginxRoot and confDir rewrite the stored certificate paths so inserted
	// certs rows point at the controller's files.
	nginxRoot          *os.Root
	confDir            string
	recordCertificates bool
}

type importAccessListRow struct {
	oldID    int64
	hasOldID bool
	newID    uint64
	rules    string
	hasRules bool
	failed   bool
}

type importCertificateRow struct {
	certificatePath string
	keyPath         string
}

type importRowOutcome int

const (
	importRowInserted importRowOutcome = iota
	importRowSkipped
	importRowFailed
)

// openImportSourceDatabase opens the untrusted backup database read only.
func openImportSourceDatabase(path string) (*sql.DB, error) {
	absolutePath, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve backup database path: %w", err)
	}
	info, err := os.Stat(absolutePath)
	if err != nil {
		return nil, fmt.Errorf("stat backup database: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("backup database is not a regular file: %s", absolutePath)
	}

	uri := url.URL{Scheme: "file", Path: filepath.ToSlash(absolutePath)}
	parameters := uri.Query()
	parameters.Set("mode", "ro")
	parameters.Set("_busy_timeout", "5000")
	uri.RawQuery = parameters.Encode()

	database, err := sql.Open("sqlite3", uri.String())
	if err != nil {
		return nil, fmt.Errorf("open backup database: %w", err)
	}
	database.SetMaxOpenConns(1)
	if err := database.PingContext(context.Background()); err != nil {
		_ = database.Close()
		return nil, fmt.Errorf("connect to backup database: %w", err)
	}
	if _, err := database.ExecContext(context.Background(), "PRAGMA query_only = ON"); err != nil {
		_ = database.Close()
		return nil, fmt.Errorf("make backup database read only: %w", err)
	}
	return database, nil
}

// readImportSourceSchema lists the tables and columns of the backup database.
// Only ordinary tables are considered; views and SQLite internals are ignored.
func readImportSourceSchema(database *sql.DB) (*importSourceSchema, error) {
	rows, err := database.Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		return nil, fmt.Errorf("list backup tables: %w", err)
	}
	tableNames := make([]string, 0)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("read backup table name: %w", err)
		}
		tableNames = append(tableNames, name)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close backup table list: %w", err)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read backup table list: %w", err)
	}
	sort.Strings(tableNames)

	schema := &importSourceSchema{tables: make(map[string]*importSourceTable, len(tableNames))}
	for _, tableName := range tableNames {
		columns, err := readImportSourceColumns(database, tableName)
		if err != nil {
			return nil, err
		}
		schema.tables[tableName] = &importSourceTable{name: tableName, columns: columns}
	}
	return schema, nil
}

func readImportSourceColumns(database *sql.DB, table string) ([]string, error) {
	rows, err := database.Query("PRAGMA table_info(" + importQuoteIdentifier(table) + ")")
	if err != nil {
		return nil, fmt.Errorf("read backup columns of %s: %w", table, err)
	}
	defer rows.Close()

	columns := make([]string, 0)
	for rows.Next() {
		var (
			columnID     int
			name         string
			columnType   string
			notNull      int
			defaultValue any
			primaryKey   int
		)
		if err := rows.Scan(&columnID, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			return nil, fmt.Errorf("read backup columns of %s: %w", table, err)
		}
		columns = append(columns, name)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read backup columns of %s: %w", table, err)
	}
	return columns, nil
}

// readImportTargetSchema lists the tables, columns and usable unique indexes of
// the controller database. Partial indexes and indexes with expressions are
// ignored because their predicate cannot be evaluated from the pragma alone;
// an insert that violates one is reported as a row level failure instead.
func readImportTargetSchema(tx *gorm.DB) (importTargetSchema, error) {
	tableNames := make([]string, 0)
	if err := tx.Raw(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`).
		Scan(&tableNames).Error; err != nil {
		return nil, fmt.Errorf("list controller tables: %w", err)
	}
	sort.Strings(tableNames)

	schema := make(importTargetSchema, len(tableNames))
	for _, tableName := range tableNames {
		table, err := readImportTargetTable(tx, tableName)
		if err != nil {
			return nil, err
		}
		schema[tableName] = table
	}
	return schema, nil
}

type importColumnInfo struct {
	ColumnID     int     `gorm:"column:cid"`
	Name         string  `gorm:"column:name"`
	Type         string  `gorm:"column:type"`
	NotNull      int     `gorm:"column:notnull"`
	DefaultValue *string `gorm:"column:dflt_value"`
	PrimaryKey   int     `gorm:"column:pk"`
}

type importIndexInfo struct {
	Sequence int    `gorm:"column:seq"`
	Name     string `gorm:"column:name"`
	Unique   int    `gorm:"column:unique"`
	Origin   string `gorm:"column:origin"`
	Partial  int    `gorm:"column:partial"`
}

type importIndexColumnInfo struct {
	Sequence int     `gorm:"column:seqno"`
	ColumnID int     `gorm:"column:cid"`
	Name     *string `gorm:"column:name"`
}

func readImportTargetTable(tx *gorm.DB, tableName string) (*importTargetTable, error) {
	columnInfos := make([]importColumnInfo, 0)
	if err := tx.Raw("PRAGMA table_info(" + importQuoteIdentifier(tableName) + ")").
		Scan(&columnInfos).Error; err != nil {
		return nil, fmt.Errorf("read controller columns of %s: %w", tableName, err)
	}

	table := &importTargetTable{
		name:          tableName,
		columns:       make([]importColumn, 0, len(columnInfos)),
		columnByName:  make(map[string]importColumn, len(columnInfos)),
		uniqueIndexes: make([][]string, 0),
	}
	for _, info := range columnInfos {
		column := importColumn{
			name:       info.Name,
			columnType: info.Type,
			notNull:    info.NotNull != 0,
			hasDefault: info.DefaultValue != nil,
			primaryKey: info.PrimaryKey != 0,
		}
		table.columns = append(table.columns, column)
		table.columnByName[column.name] = column
	}

	indexInfos := make([]importIndexInfo, 0)
	if err := tx.Raw("PRAGMA index_list(" + importQuoteIdentifier(tableName) + ")").
		Scan(&indexInfos).Error; err != nil {
		return nil, fmt.Errorf("read controller indexes of %s: %w", tableName, err)
	}

	primaryKey := make(map[string]bool, 1)
	for _, column := range table.primaryKeyColumns() {
		primaryKey[column.name] = true
	}
	for _, indexInfo := range indexInfos {
		if indexInfo.Unique == 0 || indexInfo.Partial != 0 || indexInfo.Origin == "pk" {
			continue
		}
		indexColumns := make([]importIndexColumnInfo, 0)
		if err := tx.Raw("PRAGMA index_info(" + importQuoteIdentifier(indexInfo.Name) + ")").
			Scan(&indexColumns).Error; err != nil {
			return nil, fmt.Errorf("read controller index %s of %s: %w", indexInfo.Name, tableName, err)
		}
		columns := make([]string, 0, len(indexColumns))
		usable := true
		for _, indexColumn := range indexColumns {
			if indexColumn.Name == nil {
				usable = false
				break
			}
			if primaryKey[*indexColumn.Name] {
				usable = false
				break
			}
			if _, ok := table.columnByName[*indexColumn.Name]; !ok {
				usable = false
				break
			}
			columns = append(columns, *indexColumn.Name)
		}
		if usable && len(columns) != 0 {
			table.uniqueIndexes = append(table.uniqueIndexes, columns)
		}
	}
	return table, nil
}

// importTableOrder returns the processed tables, parents before children. A
// table is processed only when the backup and the controller both have it and
// it is not excluded. The parents named by importForeignKeys also propagate
// exclusion: a table that depends on an excluded table is excluded itself. The
// parent ids inside JSON reference columns are dependencies as well.
func importTableOrder(source *importSourceSchema, target importTargetSchema) []string {
	excluded := make(map[string]bool, len(importExcludedTables))
	for table := range importExcludedTables {
		excluded[table] = true
	}
	for changed := true; changed; {
		changed = false
		for _, foreignKey := range importForeignKeys {
			if excluded[foreignKey.table] || !excluded[foreignKey.parent] {
				continue
			}
			excluded[foreignKey.table] = true
			changed = true
		}
	}

	candidates := make(map[string]bool, len(source.tables))
	names := make([]string, 0, len(source.tables))
	for tableName := range source.tables {
		if excluded[tableName] {
			continue
		}
		if _, ok := target[tableName]; !ok {
			continue
		}
		candidates[tableName] = true
		names = append(names, tableName)
	}
	sort.Strings(names)

	parents := make(map[string][]string, len(importForeignKeys))
	for _, foreignKey := range importForeignKeys {
		if !candidates[foreignKey.table] || !candidates[foreignKey.parent] {
			continue
		}
		parents[foreignKey.table] = append(parents[foreignKey.table], foreignKey.parent)
	}
	for _, reference := range importJSONReferenceDefinitions {
		if reference.deferred || !candidates[reference.table] {
			continue
		}
		for _, parent := range reference.keys {
			if !candidates[parent] {
				continue
			}
			parents[reference.table] = append(parents[reference.table], parent)
		}
	}
	for table, dependencies := range importAdditionalTableDependencies {
		if !candidates[table] {
			continue
		}
		for _, parent := range dependencies {
			if parent != table && candidates[parent] {
				parents[table] = append(parents[table], parent)
			}
		}
	}

	order := make([]string, 0, len(names))
	visited := make(map[string]bool, len(names))
	var visit func(string)
	visit = func(table string) {
		if visited[table] {
			return
		}
		visited[table] = true
		for _, parent := range parents[table] {
			visit(parent)
		}
		order = append(order, table)
	}
	for _, table := range names {
		visit(table)
	}
	return order
}

// importTable copies every row of one table in source order.
func (r *importRun) importTable(source *sql.DB, sourceTable *importSourceTable, target *importTargetTable) error {
	tableResult := ImportTableResult{Table: target.name, Notes: make([]string, 0)}
	r.tableResults = append(r.tableResults, ImportTableResult{})
	resultIndex := len(r.tableResults) - 1

	columns := importCommonColumns(sourceTable, target)
	if len(columns) == 0 {
		r.tableResults[resultIndex] = tableResult
		return nil
	}
	query := "SELECT " + strings.Join(importQuoteIdentifiers(columns), ", ") +
		" FROM " + importQuoteIdentifier(target.name)
	rows, err := source.Query(query)
	if err != nil {
		return fmt.Errorf("read backup table %s: %w", target.name, err)
	}
	defer rows.Close()

	for rows.Next() {
		values := make([]any, len(columns))
		destinations := make([]any, len(columns))
		for i := range values {
			destinations[i] = &values[i]
		}
		if err := rows.Scan(destinations...); err != nil {
			return fmt.Errorf("read a row of backup table %s: %w", target.name, err)
		}
		sourceValues := make(map[string]any, len(columns))
		for i, column := range columns {
			sourceValues[column] = values[i]
		}

		if oldID, ok := importSourcePrimaryKey(target, sourceValues); ok {
			if sourceIDs, ok := r.sourceIDs[target.name]; ok {
				sourceIDs[oldID] = true
			}
		}

		outcome, notes, err := r.importRow(target, sourceValues)
		if err != nil {
			return err
		}
		switch outcome {
		case importRowInserted:
			tableResult.Inserted++
		case importRowSkipped:
			tableResult.Skipped++
		case importRowFailed:
			tableResult.Failed++
		}
		for _, note := range notes {
			importAppendNote(&tableResult, note)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read backup table %s: %w", target.name, err)
	}

	if target.name == "access_lists" {
		if err := r.remapAccessListReferences(&tableResult); err != nil {
			return err
		}
	}

	// The certificate paths recorded per inserted row live in
	// run.certificateRows, not in the per-table result.
	r.tableResults[resultIndex] = tableResult
	return nil
}

// importRow inserts one source row as a new controller row or reports why it
// was skipped or failed. It also returns the notes of an inserted row that had
// to be adjusted, such as a rewritten certificate path or a dangling reference
// that was cleared.
func (r *importRun) importRow(target *importTargetTable, sourceValues map[string]any) (importRowOutcome, []string, error) {
	values := make(map[string]any, len(target.columns))
	for _, column := range target.columns {
		if value, ok := sourceValues[column.name]; ok {
			values[column.name] = value
		}
	}

	primaryKey := target.primaryKeyColumns()
	if len(primaryKey) == 1 {
		if importIsIntegerColumn(primaryKey[0].columnType) {
			// A new integer primary key is assigned by SQLite.
			delete(values, primaryKey[0].name)
		} else {
			// A text primary key (all model UUID keys are text) is generated
			// here because SQLite cannot generate one.
			values[primaryKey[0].name] = uuid.NewString()
		}
	}

	adjustedNotes, failure := r.remapForeignKeys(target, values)
	if failure != "" {
		return importRowFailed, []string{failure}, nil
	}

	clearedColumns := r.clearInstanceBoundColumns(target, values)
	r.clearSyncNodeIDs(values)

	existing, err := r.findConflict(target, values)
	if err != nil {
		return importRowFailed, nil, err
	}
	if existing != nil {
		if oldID, ok := importSourcePrimaryKey(target, sourceValues); ok {
			if idMap, ok := r.idMaps[target.name]; ok && existing.id != 0 {
				idMap[oldID] = existing.id
			}
		}
		return importRowSkipped, []string{existing.note}, nil
	}

	if target.name == "ingresses" {
		if failure := r.remapIngressJSON(values); failure != "" {
			return importRowFailed, []string{failure}, nil
		}
	}
	if target.name == "site_configs" {
		notes, failure := r.remapSiteConfigAlerts(values)
		if failure != "" {
			return importRowFailed, []string{failure}, nil
		}
		adjustedNotes = append(adjustedNotes, notes...)
		if note := r.siteConfigClientCertificateNote(values); note != "" {
			adjustedNotes = append(adjustedNotes, note)
		}
	}
	if target.name == "namespaces" {
		notes, failure := r.clearNamespaceLegacyMemberNames(values)
		if failure != "" {
			return importRowFailed, []string{failure}, nil
		}
		adjustedNotes = append(adjustedNotes, notes...)
		if note := r.clearNamespaceReplicaSource(values); note != "" {
			adjustedNotes = append(adjustedNotes, note)
		}
	}

	// A required target column without a source column fails the row, not the
	// import. The check runs after the conflict lookup: a controller row that
	// already exists is skipped, not failed.
	for _, column := range target.columns {
		if column.primaryKey {
			continue
		}
		if !column.notNull || column.hasDefault {
			continue
		}
		if _, ok := values[column.name]; !ok {
			return importRowFailed, []string{fmt.Sprintf("target column %s.%s is required but the backup has no such column", target.name, column.name)}, nil
		}
	}

	if target.name == "certs" {
		adjustedNotes = append(adjustedNotes, r.rewriteCertificatePaths(values)...)
	}

	newID, err := r.insertRow(target, values)
	if err != nil {
		var constraintErr sqlite3.Error
		if errors.As(err, &constraintErr) && constraintErr.Code == sqlite3.ErrConstraint {
			return importRowFailed, []string{fmt.Sprintf("insert rejected by a controller constraint: %v", err)}, nil
		}
		return importRowFailed, nil, err
	}

	for _, column := range clearedColumns {
		r.clearedColumns[target.name+"."+column] = true
	}
	oldID, hasOldID := importSourcePrimaryKey(target, sourceValues)
	if target.name == "certs" && r.recordCertificates {
		// The copy stage resolves the paths exactly as the backup stored them.
		certificatePath := importStringValue(sourceValues["ssl_certificate_path"])
		keyPath := importStringValue(sourceValues["ssl_certificate_key_path"])
		if certificatePath != "" || keyPath != "" {
			r.certificateRows = append(r.certificateRows, importCertificateRow{
				certificatePath: certificatePath,
				keyPath:         keyPath,
			})
		}
	}
	if target.name == "access_lists" {
		rules, hasRules := values["rules"]
		r.accessLists = append(r.accessLists, importAccessListRow{
			oldID:    oldID,
			hasOldID: hasOldID,
			newID:    newID,
			rules:    importStringValue(rules),
			hasRules: hasRules,
		})
	}

	if hasOldID {
		if idMap, ok := r.idMaps[target.name]; ok && newID != 0 {
			idMap[oldID] = newID
		}
	}
	return importRowInserted, adjustedNotes, nil
}

// remapForeignKeys replaces every source parent id by the id of the imported
// (or already present) controller parent row.
//
// A non-zero id is interpreted as follows:
//   - parent processed and mapped: remap.
//   - parent processed, the id was seen in the backup but has no mapping: the
//     parent row failed, so this row fails as well.
//   - the id was never seen in the backup, or the parent table is not in the
//     backup at all: the backup itself is dangling. A nullable target column is
//     set to NULL (the row is kept and a note is added); a NOT NULL target
//     column fails the row.
func (r *importRun) remapForeignKeys(target *importTargetTable, values map[string]any) (notes []string, failure string) {
	for _, foreignKey := range importForeignKeys {
		if foreignKey.table != target.name {
			continue
		}
		value, ok := values[foreignKey.column]
		if !ok || value == nil {
			continue
		}
		oldID, ok := importIntegerValue(value)
		if !ok {
			return nil, fmt.Sprintf("%s.%s is not a numeric id", target.name, foreignKey.column)
		}
		if oldID == 0 {
			continue
		}
		if r.processed[foreignKey.parent] {
			if newID, found := r.idMaps[foreignKey.parent][oldID]; found {
				values[foreignKey.column] = newID
				continue
			}
			if r.sourceIDs[foreignKey.parent][oldID] {
				return nil, fmt.Sprintf("%s.%s references %s id %d, which was not imported", target.name, foreignKey.column, foreignKey.parent, oldID)
			}
		}
		column := target.columnByName[foreignKey.column]
		if column.notNull {
			return nil, fmt.Sprintf("%s=%d references missing %s id %d and the column is NOT NULL", foreignKey.column, oldID, foreignKey.parent, oldID)
		}
		values[foreignKey.column] = nil
		notes = append(notes, fmt.Sprintf("%s=%d references missing %s id %d, set to NULL", foreignKey.column, oldID, foreignKey.parent, oldID))
	}
	return notes, ""
}

// rewriteCertificatePaths resolves the stored certificate paths against the
// backup nginx tree and stores the controller destination path on the inserted
// row when it differs. A path that cannot be resolved keeps its stored value;
// the copy stage reports it as failed after the transaction committed.
func (r *importRun) rewriteCertificatePaths(values map[string]any) []string {
	if r.nginxRoot == nil || strings.TrimSpace(r.confDir) == "" {
		return nil
	}
	notes := make([]string, 0, 2)
	for _, column := range []string{"ssl_certificate_path", "ssl_certificate_key_path"} {
		value, ok := values[column]
		if !ok {
			continue
		}
		storedPath := importStringValue(value)
		if strings.TrimSpace(storedPath) == "" {
			continue
		}
		relativePath, err := importSourceRelativePath(r.nginxRoot, storedPath)
		if err != nil {
			continue
		}
		destination := filepath.Join(r.confDir, relativePath)
		if destination == storedPath {
			continue
		}
		values[column] = destination
		notes = append(notes, fmt.Sprintf("%s=%s rewritten to %s", column, storedPath, destination))
	}
	return notes
}

// remapIngressJSON remaps the certificate and credential ids embedded in the
// ingresses status and spec columns. A non-zero reference that cannot be
// resolved fails the row so no foreign id is ever stored.
func (r *importRun) remapIngressJSON(values map[string]any) string {
	for _, definition := range importJSONReferenceDefinitions {
		if definition.table != "ingresses" {
			continue
		}
		value, ok := values[definition.column]
		if !ok {
			continue
		}
		raw := importStringValue(value)
		if strings.TrimSpace(raw) == "" || strings.TrimSpace(raw) == "null" {
			continue
		}
		root, err := importDecodeJSON(raw)
		if err != nil {
			return fmt.Sprintf("%s is not valid JSON: %v", definition.column, err)
		}
		changed, failure := importRemapJSONIDs(root, definition.keys, r.resolveJSONReference)
		if failure != "" {
			return definition.column + ": " + failure
		}
		if !changed {
			continue
		}
		encoded, err := json.Marshal(root)
		if err != nil {
			return fmt.Sprintf("%s cannot be encoded: %v", definition.column, err)
		}
		values[definition.column] = string(encoded)
	}
	return ""
}

func (r *importRun) resolveJSONReference(parent string, oldID int64) (uint64, bool) {
	newID, found := r.idMaps[parent][oldID]
	return newID, found && newID != 0
}

// remapSiteConfigAlerts remaps the external notification ids of
// health_check_alert. A non-zero id that has no imported controller channel is
// dropped, because sending an alert to an unrelated controller channel would
// be worse than not sending it. Invalid JSON fails the row.
func (r *importRun) remapSiteConfigAlerts(values map[string]any) ([]string, string) {
	value, ok := values["health_check_alert"]
	if !ok || value == nil {
		return nil, ""
	}
	raw := importStringValue(value)
	if strings.TrimSpace(raw) == "" || strings.TrimSpace(raw) == "null" {
		return nil, ""
	}
	root, err := importDecodeJSON(raw)
	if err != nil {
		return nil, fmt.Sprintf("health_check_alert is not valid JSON: %v", err)
	}
	alert, ok := root.(map[string]any)
	if !ok {
		return nil, "health_check_alert is not a JSON object"
	}
	notifyIDs, ok := alert["external_notify_ids"]
	if !ok || notifyIDs == nil {
		return nil, ""
	}
	list, ok := notifyIDs.([]any)
	if !ok {
		return nil, "health_check_alert.external_notify_ids is not an array"
	}

	remapped := make([]any, 0, len(list))
	changed := false
	dropped := 0
	for _, item := range list {
		oldID, ok := importJSONInteger(item)
		if !ok {
			return nil, "health_check_alert.external_notify_ids contains a non-numeric id"
		}
		if oldID == 0 {
			remapped = append(remapped, item)
			continue
		}
		newID, found := r.idMaps["external_notifies"][oldID]
		if !found || newID == 0 {
			dropped++
			changed = true
			continue
		}
		remapped = append(remapped, json.Number(strconv.FormatUint(newID, 10)))
		changed = true
	}
	if !changed {
		return nil, ""
	}
	alert["external_notify_ids"] = remapped
	encoded, err := json.Marshal(alert)
	if err != nil {
		return nil, fmt.Sprintf("health_check_alert cannot be encoded: %v", err)
	}
	values["health_check_alert"] = string(encoded)

	if dropped == 0 {
		return nil, ""
	}
	return []string{fmt.Sprintf("health_check_alert.external_notify_ids: dropped %d unresolvable id(s)", dropped)}, ""
}

// clearNamespaceReplicaSource clears the marker that binds a namespace to the
// controller instance it was replicated from. An imported namespace is a plain
// local namespace, and keeping the marker could also violate the partial unique
// index against an unrelated controller namespace.
func (r *importRun) clearNamespaceReplicaSource(values map[string]any) string {
	value, ok := values["replica_source"]
	if !ok || value == nil {
		return ""
	}
	source := importStringValue(value)
	if strings.TrimSpace(source) == "" {
		return ""
	}
	values["replica_source"] = nil
	return fmt.Sprintf("replica_source cleared (%s)", source)
}

// siteConfigClientCertificateNote reports the client certificate paths of a
// health check configuration. The files are never copied into the controller,
// so the note warns that the stored paths refer to the source instance. The
// decode is lenient: invalid or unexpected JSON only means no note.
func (r *importRun) siteConfigClientCertificateNote(values map[string]any) string {
	value, ok := values["health_check_config"]
	if !ok || value == nil {
		return ""
	}
	raw := importStringValue(value)
	if strings.TrimSpace(raw) == "" || strings.TrimSpace(raw) == "null" {
		return ""
	}
	root, err := importDecodeJSON(raw)
	if err != nil {
		return ""
	}
	config, ok := root.(map[string]any)
	if !ok {
		return ""
	}
	for _, key := range []string{"client_cert", "client_key"} {
		path, ok := config[key].(string)
		if ok && strings.TrimSpace(path) != "" {
			return "health_check_config.client_cert/client_key reference files that were not imported"
		}
	}
	return ""
}

// clearNamespaceLegacyMemberNames clears the legacy member names of a namespace.
// The map is keyed by source node ids, and nodes are never imported, so a kept
// key could collide with an unrelated controller node.
func (r *importRun) clearNamespaceLegacyMemberNames(values map[string]any) ([]string, string) {
	value, ok := values["legacy_member_names"]
	if !ok || value == nil {
		return nil, ""
	}
	raw := importStringValue(value)
	if strings.TrimSpace(raw) == "" || strings.TrimSpace(raw) == "null" {
		return nil, ""
	}
	root, err := importDecodeJSON(raw)
	if err != nil {
		return nil, fmt.Sprintf("legacy_member_names is not valid JSON: %v", err)
	}
	members, ok := root.(map[string]any)
	if !ok {
		return nil, "legacy_member_names is not a JSON object"
	}
	if len(members) == 0 {
		return nil, ""
	}
	values["legacy_member_names"] = "{}"
	return []string{fmt.Sprintf("legacy_member_names cleared (%d source node id(s))", len(members))}, ""
}

// remapAccessListReferences resolves the self references of rules of the rows
// this import inserted. A row with an unresolvable non-zero ref is deleted
// again and counted as failed; only inserted rows are updated.
func (r *importRun) remapAccessListReferences(result *ImportTableResult) error {
	if len(r.accessLists) == 0 {
		return nil
	}
	deleted := make(map[uint64]bool)
	resolve := func(parent string, oldID int64) (uint64, bool) {
		if parent != "access_lists" {
			return 0, false
		}
		newID, found := r.idMaps["access_lists"][oldID]
		if !found || newID == 0 || deleted[newID] {
			return 0, false
		}
		return newID, true
	}

	for {
		failedNow := false
		for i := range r.accessLists {
			row := &r.accessLists[i]
			if row.failed || deleted[row.newID] {
				continue
			}
			if !row.hasRules || strings.TrimSpace(row.rules) == "" {
				continue
			}
			root, err := importDecodeJSON(row.rules)
			if err != nil {
				if deleteErr := r.failAccessListRow(result, row, deleted, fmt.Sprintf("access_lists rules are not valid JSON: %v", err)); deleteErr != nil {
					return deleteErr
				}
				failedNow = true
				continue
			}
			if _, failure := importRemapJSONIDs(root, map[string]string{"ref_id": "access_lists"}, resolve); failure != "" {
				if deleteErr := r.failAccessListRow(result, row, deleted, failure); deleteErr != nil {
					return deleteErr
				}
				failedNow = true
			}
		}
		if !failedNow {
			break
		}
	}

	for i := range r.accessLists {
		row := &r.accessLists[i]
		if row.failed || deleted[row.newID] || !row.hasRules {
			continue
		}
		root, err := importDecodeJSON(row.rules)
		if err != nil {
			continue
		}
		changed, failure := importRemapJSONIDs(root, map[string]string{"ref_id": "access_lists"}, resolve)
		if failure != "" || !changed {
			continue
		}
		encoded, err := json.Marshal(root)
		if err != nil {
			continue
		}
		if err := r.tx.Exec(
			"UPDATE "+importQuoteIdentifier("access_lists")+" SET "+importQuoteIdentifier("rules")+" = ? WHERE "+importQuoteIdentifier("id")+" = ?",
			string(encoded), row.newID).Error; err != nil {
			return fmt.Errorf("remap access_lists rules of inserted row %d: %w", row.newID, err)
		}
	}
	return nil
}

func (r *importRun) failAccessListRow(result *ImportTableResult, row *importAccessListRow, deleted map[uint64]bool, failure string) error {
	if err := r.tx.Exec(
		"DELETE FROM "+importQuoteIdentifier("access_lists")+" WHERE "+importQuoteIdentifier("id")+" = ?",
		row.newID).Error; err != nil {
		return fmt.Errorf("delete access_lists row %d with an unresolvable reference: %w", row.newID, err)
	}
	row.failed = true
	deleted[row.newID] = true
	if row.hasOldID {
		delete(r.idMaps["access_lists"], row.oldID)
	}
	if result.Inserted > 0 {
		result.Inserted--
	}
	result.Failed++
	importAppendNote(result, failure)
	return nil
}

// importDecodeJSON decodes a column into generic JSON values, keeping every
// number as json.Number so ids and other numbers survive a marshal losslessly.
func importDecodeJSON(raw string) (any, error) {
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	var root any
	if err := decoder.Decode(&root); err != nil {
		return nil, err
	}
	return root, nil
}

// importRemapJSONIDs walks a decoded JSON value and remaps every id under one
// of the given keys. A non-zero id that cannot be resolved is reported as a
// failure, so a caller never stores a foreign id. Zero stays zero.
func importRemapJSONIDs(root any, keys map[string]string, resolve func(parent string, oldID int64) (uint64, bool)) (changed bool, failure string) {
	switch typed := root.(type) {
	case map[string]any:
		for key, value := range typed {
			if parent, ok := keys[key]; ok && value != nil {
				oldID, ok := importJSONInteger(value)
				if !ok {
					return changed, fmt.Sprintf("%s has a non-numeric id", key)
				}
				if oldID != 0 {
					newID, found := resolve(parent, oldID)
					if !found {
						return changed, fmt.Sprintf("%s=%d references missing %s id %d", key, oldID, parent, oldID)
					}
					typed[key] = json.Number(strconv.FormatUint(newID, 10))
					changed = true
				}
			}
			nestedChanged, nestedFailure := importRemapJSONIDs(value, keys, resolve)
			if nestedFailure != "" {
				return changed, nestedFailure
			}
			changed = changed || nestedChanged
		}
	case []any:
		for _, value := range typed {
			nestedChanged, nestedFailure := importRemapJSONIDs(value, keys, resolve)
			if nestedFailure != "" {
				return changed, nestedFailure
			}
			changed = changed || nestedChanged
		}
	}
	return changed, ""
}

func importJSONInteger(value any) (int64, bool) {
	switch typed := value.(type) {
	case json.Number:
		parsed, err := strconv.ParseInt(typed.String(), 10, 64)
		return parsed, err == nil
	case float64:
		return int64(typed), true
	case int64:
		return typed, true
	case int:
		return int64(typed), true
	default:
		return 0, false
	}
}

// clearInstanceBoundColumns sets the encrypted and instance-bound columns of an
// inserted row to NULL and returns the names of the columns that had data.
func (r *importRun) clearInstanceBoundColumns(target *importTargetTable, values map[string]any) []string {
	cleared := make([]string, 0)
	for _, credential := range portableCredentialColumns {
		if credential.table != target.name {
			continue
		}
		value, ok := values[credential.column]
		if !ok {
			continue
		}
		if value != nil {
			cleared = append(cleared, credential.column)
		}
		values[credential.column] = nil
	}
	for _, instanceBound := range importInstanceBoundColumns {
		if instanceBound.table != target.name {
			continue
		}
		value, ok := values[instanceBound.column]
		if !ok {
			continue
		}
		if value != nil {
			cleared = append(cleared, instanceBound.column)
		}
		values[instanceBound.column] = nil
	}
	return cleared
}

func (r *importRun) clearSyncNodeIDs(values map[string]any) {
	if _, ok := values[importSyncNodeIDsColumn]; !ok {
		return
	}
	values[importSyncNodeIDsColumn] = "[]"
}

func (r *importRun) clearedColumnList() []string {
	cleared := make([]string, 0, len(r.clearedColumns))
	for tableColumn := range r.clearedColumns {
		cleared = append(cleared, tableColumn)
	}
	sort.Strings(cleared)
	return cleared
}

type importConflict struct {
	id   uint64
	note string
}

// findConflict looks for a controller row with the same unique index or natural
// key. It returns nil when the source row is not present yet.
func (r *importRun) findConflict(target *importTargetTable, values map[string]any) (*importConflict, error) {
	keys := make([][]string, 0, len(target.uniqueIndexes)+len(importNaturalKeys[target.name]))
	keys = append(keys, target.uniqueIndexes...)
	for _, naturalKey := range importNaturalKeys[target.name] {
		keys = append(keys, naturalKey)
	}

	primaryKey := target.primaryKeyColumns()
	for _, key := range keys {
		if len(key) == 0 {
			continue
		}
		if !importValuesHaveColumns(values, key) {
			continue
		}
		existing, found, err := r.lookupConflict(target, primaryKey, key, values)
		if err != nil {
			return nil, err
		}
		if found {
			return existing, nil
		}
	}
	return nil, nil
}

func (r *importRun) lookupConflict(target *importTargetTable, primaryKey []importColumn, key []string, values map[string]any) (*importConflict, bool, error) {
	conditions := make([]string, 0, len(key))
	arguments := make([]any, 0, len(key))
	for _, columnName := range key {
		column := target.columnByName[columnName]
		condition, conditionArguments := importEqualityCondition(column, values[columnName])
		conditions = append(conditions, condition)
		arguments = append(arguments, conditionArguments...)
	}

	selected := make([]string, 0, len(primaryKey)+len(key))
	for _, column := range primaryKey {
		selected = append(selected, importQuoteIdentifier(column.name))
	}
	for _, columnName := range key {
		selected = append(selected, importQuoteIdentifier(columnName))
	}
	if len(selected) == 0 {
		return nil, false, nil
	}

	query := "SELECT " + strings.Join(selected, ", ") +
		" FROM " + importQuoteIdentifier(target.name) +
		" WHERE " + strings.Join(conditions, " AND ") + " LIMIT 1"
	rowValues := make([]any, len(selected))
	destinations := make([]any, len(selected))
	for i := range rowValues {
		destinations[i] = &rowValues[i]
	}
	err := r.tx.Raw(query, arguments...).Row().Scan(destinations...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("check existing %s row: %w", target.name, err)
	}

	conflict := &importConflict{}
	if len(primaryKey) == 1 && importIsIntegerColumn(primaryKey[0].columnType) {
		if id, ok := importIntegerValue(rowValues[0]); ok && id > 0 {
			conflict.id = uint64(id)
		}
	}

	keyParts := make([]string, 0, len(key))
	existingParts := make([]string, 0, len(key))
	for i, columnName := range key {
		keyParts = append(keyParts, columnName+"="+importFormatValue(values[columnName]))
		existingParts = append(existingParts, importFormatValue(rowValues[len(primaryKey)+i]))
	}
	conflict.note = strings.Join(keyParts, ",") + " conflicts with " + strings.Join(existingParts, ",")
	return conflict, true, nil
}

func (r *importRun) insertRow(target *importTargetTable, values map[string]any) (uint64, error) {
	columns := make([]string, 0, len(values))
	arguments := make([]any, 0, len(values))
	for _, column := range target.columns {
		value, ok := values[column.name]
		if !ok {
			continue
		}
		columns = append(columns, importQuoteIdentifier(column.name))
		arguments = append(arguments, value)
	}
	placeholders := make([]string, len(columns))
	for i := range placeholders {
		placeholders[i] = "?"
	}
	statement := "INSERT INTO " + importQuoteIdentifier(target.name) +
		" (" + strings.Join(columns, ", ") + ")" +
		" VALUES (" + strings.Join(placeholders, ", ") + ")"
	if err := r.tx.Exec(statement, arguments...).Error; err != nil {
		return 0, err
	}

	primaryKey := target.primaryKeyColumns()
	if len(primaryKey) == 1 && importIsIntegerColumn(primaryKey[0].columnType) {
		var rowID int64
		if err := r.tx.Raw("SELECT last_insert_rowid()").Row().Scan(&rowID); err != nil {
			return 0, fmt.Errorf("read the new id of %s: %w", target.name, err)
		}
		return uint64(rowID), nil
	}
	return 0, nil
}

// importSourcePrimaryKey returns the source primary key value when the source
// and target use one integer primary key column.
func importSourcePrimaryKey(target *importTargetTable, sourceValues map[string]any) (int64, bool) {
	if !target.hasIntegerPrimaryKey() {
		return 0, false
	}
	primaryKey := target.primaryKeyColumns()[0]
	value, ok := sourceValues[primaryKey.name]
	if !ok {
		return 0, false
	}
	return importIntegerValue(value)
}

func importCommonColumns(source *importSourceTable, target *importTargetTable) []string {
	sourceColumns := make(map[string]bool, len(source.columns))
	for _, column := range source.columns {
		sourceColumns[column] = true
	}
	columns := make([]string, 0, len(target.columns))
	for _, column := range target.columns {
		if sourceColumns[column.name] {
			columns = append(columns, column.name)
		}
	}
	return columns
}

func importAppendNote(result *ImportTableResult, note string) {
	if note == "" || len(result.Notes) >= importNotesLimit {
		return
	}
	result.Notes = append(result.Notes, note)
}

func importValuesHaveColumns(values map[string]any, columns []string) bool {
	for _, column := range columns {
		if _, ok := values[column]; !ok {
			return false
		}
	}
	return true
}

// importEqualityCondition builds one case-insensitive comparison. NULL is
// compared with IS NULL because = NULL never matches.
func importEqualityCondition(column importColumn, value any) (string, []any) {
	identifier := importQuoteIdentifier(column.name)
	if value == nil {
		return identifier + " IS NULL", nil
	}
	if importIsTextColumn(column.columnType) {
		return identifier + " = ? COLLATE NOCASE", []any{value}
	}
	return identifier + " = ?", []any{value}
}

func importIsTextColumn(columnType string) bool {
	upper := strings.ToUpper(columnType)
	return strings.Contains(upper, "CHAR") || strings.Contains(upper, "CLOB") ||
		strings.Contains(upper, "TEXT") || strings.Contains(upper, "UUID")
}

func importIsIntegerColumn(columnType string) bool {
	return strings.Contains(strings.ToUpper(columnType), "INT")
}

func importIntegerValue(value any) (int64, bool) {
	switch typed := value.(type) {
	case int64:
		return typed, true
	case int:
		return int64(typed), true
	case int32:
		return int64(typed), true
	case uint64:
		return int64(typed), true
	case uint:
		return int64(typed), true
	case float64:
		return int64(typed), true
	case []byte:
		parsed, err := strconv.ParseInt(string(typed), 10, 64)
		return parsed, err == nil
	case string:
		parsed, err := strconv.ParseInt(typed, 10, 64)
		return parsed, err == nil
	default:
		return 0, false
	}
}

func importStringValue(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	case []byte:
		return string(typed)
	default:
		return fmt.Sprint(value)
	}
}

func importFormatValue(value any) string {
	if value == nil {
		return "NULL"
	}
	return importStringValue(value)
}

func importQuoteIdentifiers(identifiers []string) []string {
	quoted := make([]string, len(identifiers))
	for i, identifier := range identifiers {
		quoted[i] = importQuoteIdentifier(identifier)
	}
	return quoted
}

// importQuoteIdentifier quotes a SQLite identifier, doubling embedded quotes so
// a table or column name of an untrusted backup database cannot break out of
// the quoted context.
func importQuoteIdentifier(identifier string) string {
	return `"` + strings.ReplaceAll(identifier, `"`, `""`) + `"`
}

// importCertificateFiles copies the certificate and private key of every
// inserted certs row. It runs after the transaction committed, is add only and
// reports every outcome instead of failing the whole import.
func importCertificateFiles(nginxDir string, certificates []importCertificateRow) ImportCertFiles {
	result := ImportCertFiles{
		Copied:  make([]string, 0),
		Skipped: make([]string, 0),
		Failed:  make([]string, 0),
	}
	sourceRoot, err := os.OpenRoot(nginxDir)
	if err != nil {
		return importCertificateFilesAllFailed(result, certificates, fmt.Errorf("open backup nginx directory: %w", err))
	}
	defer sourceRoot.Close()

	confDir := nginx.GetConfPath()
	if strings.TrimSpace(confDir) == "" {
		return importCertificateFilesAllFailed(result, certificates, errors.New("controller nginx configuration directory is unknown"))
	}
	destinationRoot, err := os.OpenRoot(confDir)
	if err != nil {
		return importCertificateFilesAllFailed(result, certificates, fmt.Errorf("open controller nginx directory: %w", err))
	}
	defer destinationRoot.Close()

	for _, certificate := range certificates {
		for _, storedPath := range []string{certificate.certificatePath, certificate.keyPath} {
			if strings.TrimSpace(storedPath) == "" {
				continue
			}
			destination, copied, err := importCopyCertificateFile(sourceRoot, destinationRoot, confDir, storedPath)
			switch {
			case err != nil:
				result.Failed = append(result.Failed, storedPath+": "+err.Error())
			case copied:
				result.Copied = append(result.Copied, destination)
			default:
				result.Skipped = append(result.Skipped, destination)
			}
		}
	}
	return result
}

func importCertificateFilesAllFailed(result ImportCertFiles, certificates []importCertificateRow, err error) ImportCertFiles {
	for _, certificate := range certificates {
		for _, storedPath := range []string{certificate.certificatePath, certificate.keyPath} {
			if strings.TrimSpace(storedPath) == "" {
				continue
			}
			result.Failed = append(result.Failed, storedPath+": "+err.Error())
		}
	}
	return result
}

// importCopyCertificateFile copies one file from the backup nginx tree to the
// matching relative path below the controller nginx configuration directory.
// Both resolutions go through os.Root, so "..", absolute paths and symlinks
// that leave their tree are rejected.
func importCopyCertificateFile(sourceRoot, destinationRoot *os.Root, confDir, storedPath string) (string, bool, error) {
	relativePath, err := importSourceRelativePath(sourceRoot, storedPath)
	if err != nil {
		return "", false, err
	}

	sourceFile, err := sourceRoot.Open(relativePath)
	if err != nil {
		return "", false, fmt.Errorf("open source certificate file: %w", err)
	}
	sourceInfo, err := sourceFile.Stat()
	if err != nil {
		_ = sourceFile.Close()
		return "", false, fmt.Errorf("stat source certificate file: %w", err)
	}
	if !sourceInfo.Mode().IsRegular() {
		_ = sourceFile.Close()
		return "", false, errors.New("source certificate path is not a regular file")
	}
	defer sourceFile.Close()

	destination := filepath.Join(confDir, relativePath)
	if _, err := destinationRoot.Lstat(relativePath); err == nil {
		return destination, false, nil
	} else if !os.IsNotExist(err) {
		return "", false, fmt.Errorf("stat destination certificate file: %w", err)
	}
	if directory := filepath.Dir(relativePath); directory != "." {
		if err := destinationRoot.MkdirAll(directory, 0o755); err != nil {
			return "", false, fmt.Errorf("create destination certificate directory: %w", err)
		}
	}

	permissions := sourceInfo.Mode().Perm()
	if permissions == 0 {
		permissions = 0o644
	}
	destinationFile, err := destinationRoot.OpenFile(relativePath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, permissions)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return destination, false, nil
		}
		return "", false, fmt.Errorf("create destination certificate file: %w", err)
	}
	if _, err := io.Copy(destinationFile, sourceFile); err != nil {
		_ = destinationFile.Close()
		return "", false, fmt.Errorf("copy certificate file: %w", err)
	}
	if err := destinationFile.Close(); err != nil {
		return "", false, fmt.Errorf("close destination certificate file: %w", err)
	}
	return destination, true, nil
}

// importSourceRelativePath maps a certificate path stored by the source
// instance to the same path below ssl/ in the extracted nginx tree. The stored
// path is usually absolute (for example /etc/nginx/ssl/example/fullchain.cer)
// and the extracted tree starts at the source nginx configuration directory, so
// the longest existing suffix that begins with ssl is the relative path. Any
// ".." component is rejected before the file system is touched, and a path
// outside ssl/ is rejected so no file can be created elsewhere in the
// controller nginx tree.
func importSourceRelativePath(root *os.Root, storedPath string) (string, error) {
	normalized := strings.ReplaceAll(strings.TrimSpace(storedPath), "\\", "/")
	if normalized == "" {
		return "", errors.New("certificate path is empty")
	}
	absolute := strings.HasPrefix(normalized, "/")
	parts := strings.Split(normalized, "/")
	components := make([]string, 0, len(parts))
	for _, part := range parts {
		switch part {
		case "", ".":
			continue
		case "..":
			return "", fmt.Errorf("path escapes the backup nginx directory: %s", storedPath)
		default:
			components = append(components, part)
		}
	}
	if len(components) == 0 {
		return "", fmt.Errorf("path escapes the backup nginx directory: %s", storedPath)
	}

	candidates := make([][]string, 0, len(components))
	if absolute {
		for i := 0; i < len(components); i++ {
			candidates = append(candidates, components[i:])
		}
	} else {
		candidates = append(candidates, components)
	}
	for _, candidate := range candidates {
		// Certificates live below ssl/ on the controller (the product stores
		// them with nginx.GetConfPath("ssl", name)). Anything else must never
		// be copied into the controller nginx tree.
		if len(candidate) == 0 || candidate[0] != "ssl" {
			continue
		}
		relativePath := filepath.FromSlash(strings.Join(candidate, "/"))
		info, err := root.Stat(relativePath)
		if err != nil {
			continue
		}
		if info.Mode().IsRegular() {
			return relativePath, nil
		}
	}
	return "", fmt.Errorf("certificate path is not a regular file below the ssl directory of the backup nginx tree: %s", storedPath)
}
