package certnode

import (
	"context"
	"fmt"
	"os"

	"github.com/0xJacky/Nginx-UI/internal/nodedb"
	"github.com/0xJacky/Nginx-UI/internal/nodedb/certshard"
)

// Status is the certs.status response. Counts is the record count per node-owned
// table and doubles as the controller-side seed marker: once certificates is
// non-zero the controller knows the node slice exists.
type Status struct {
	OK             bool             `json:"ok"`
	Path           string           `json:"path"`
	NodeKey        string           `json:"node_key"`
	Module         string           `json:"module"`
	SchemaVersion  int64            `json:"schema_version"`
	FormatVersion  string           `json:"format_version"`
	Size           int64            `json:"size"`
	Mode           string           `json:"mode"`
	Integrity      string           `json:"integrity"`
	Counts         map[string]int64 `json:"counts"`
	SchemaVersions map[string]int64 `json:"schema_versions"`
}

// Status reports the database location, its file mode, the record counts, the
// migration versions and the integrity check result. An integrity failure is
// reported in the Integrity field instead of failing the action, so an operator
// still receives the path and the counts of a damaged database.
func (n *Node) Status(ctx context.Context) (Status, error) {
	info, err := os.Stat(n.Path())
	if err != nil {
		return Status{}, fmt.Errorf("stat node database: %w", err)
	}
	counts, err := n.counts(ctx)
	if err != nil {
		return Status{}, err
	}
	schemaVersions, err := n.schemaVersions(ctx)
	if err != nil {
		return Status{}, err
	}
	integrity := "ok"
	if err := n.db.IntegrityCheck(ctx); err != nil {
		integrity = err.Error()
	}
	return Status{
		OK:             true,
		Path:           n.Path(),
		NodeKey:        n.nodeKey,
		Module:         ModuleName,
		SchemaVersion:  certshard.SchemaVersion,
		FormatVersion:  nodedb.FormatVersion,
		Size:           info.Size(),
		Mode:           info.Mode().String(),
		Integrity:      integrity,
		Counts:         counts,
		SchemaVersions: schemaVersions,
	}, nil
}

// counts returns the certificate record and certificate file counts.
func (n *Node) counts(ctx context.Context) (map[string]int64, error) {
	certificates, err := n.store.Count(ctx, certshard.Filters{})
	if err != nil {
		return nil, fmt.Errorf("count certificate records: %w", err)
	}
	var files int64
	if err := n.db.SQL().QueryRowContext(ctx, "SELECT count(*) FROM cert_files").Scan(&files); err != nil {
		return nil, fmt.Errorf("count certificate files: %w", err)
	}
	return map[string]int64{
		"certificates": certificates,
		"cert_files":   files,
	}, nil
}

// schemaVersions returns the highest applied version per module.
func (n *Node) schemaVersions(ctx context.Context) (map[string]int64, error) {
	applied, err := n.db.AppliedMigrations(ctx)
	if err != nil {
		return nil, err
	}
	versions := make(map[string]int64, len(applied)+1)
	for _, item := range applied {
		if item.Version > versions[item.Module] {
			versions[item.Module] = item.Version
		}
	}
	if _, ok := versions[certshard.Module]; !ok {
		versions[certshard.Module] = 0
	}
	return versions, nil
}
