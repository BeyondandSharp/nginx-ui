package main

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/nodedb/legacy/archive"
)

// actionNginxImport imports the nginx-management tables of an archive into the
// node database. The archive is params.archive_path or params.archive (base64).
func actionNginxImport(ctx context.Context, params map[string]any, getenv func(string) string) any {
	return actionLegacyImport(ctx, params, getenv, archive.ScopeNginx)
}

// actionCertsImport imports the cert-store tables of an archive into the node
// database. Material is sealed only when NGINX_UI_NODE_DB_KEY is configured;
// otherwise the metadata is imported and the material is reported as skipped.
func actionCertsImport(ctx context.Context, params map[string]any, getenv func(string) string) any {
	return actionLegacyImport(ctx, params, getenv, archive.ScopeCerts)
}

// actionNginxVerify verifies the nginx-management tables of an archive against
// the node database.
func actionNginxVerify(ctx context.Context, params map[string]any, getenv func(string) string) any {
	return actionLegacyVerify(ctx, params, getenv, archive.ScopeNginx)
}

// actionCertsVerify verifies the cert-store tables and the certificate file
// fingerprints of an archive against the node database.
func actionCertsVerify(ctx context.Context, params map[string]any, getenv func(string) string) any {
	return actionLegacyVerify(ctx, params, getenv, archive.ScopeCerts)
}

// actionLegacyImport implements the import actions for one scope.
func actionLegacyImport(ctx context.Context, params map[string]any, getenv func(string) string, scope archive.Scope) any {
	doc, err := legacyArchiveParam(params)
	if err != nil {
		return failure(err.Error())
	}
	_, nodeKey, path, sealer, err := nodeDBEnv(getenv)
	if err != nil {
		return failure(err.Error())
	}
	report, importErr := archive.Import(ctx, doc, archive.ImportOptions{
		DatabasePath: path,
		NodeKey:      nodeKey,
		Sealer:       sealer,
		Scope:        scope,
	})
	if importErr != nil && report.Error == "" {
		report.OK = false
		report.Error = importErr.Error()
	}
	return report
}

// actionLegacyVerify implements the verification actions for one scope.
func actionLegacyVerify(ctx context.Context, params map[string]any, getenv func(string) string, scope archive.Scope) any {
	doc, err := legacyArchiveParam(params)
	if err != nil {
		return failure(err.Error())
	}
	_, nodeKey, path, _, err := nodeDBEnv(getenv)
	if err != nil {
		return failure(err.Error())
	}
	report, verifyErr := archive.Verify(ctx, doc, archive.VerifyOptions{
		DatabasePath: path,
		NodeKey:      nodeKey,
		Scope:        scope,
	})
	if verifyErr != nil && report.Error == "" {
		report.OK = false
		report.Error = verifyErr.Error()
	}
	return report
}

// legacyArchiveParam reads the archive from params.archive_path or from the
// base64 params.archive.
func legacyArchiveParam(params map[string]any) (*archive.Archive, error) {
	if path := strings.TrimSpace(stringParam(params, "archive_path")); path != "" {
		return archive.ReadFile(path)
	}
	encoded := strings.TrimSpace(stringParam(params, "archive"))
	if encoded == "" {
		return nil, errors.New("params.archive_path or params.archive is required")
	}
	data, err := decodeArchiveBase64(encoded)
	if err != nil {
		return nil, err
	}
	return archive.Decode(data)
}

// decodeArchiveBase64 accepts standard, raw and URL-safe base64.
func decodeArchiveBase64(value string) ([]byte, error) {
	for _, encoding := range []*base64.Encoding{
		base64.StdEncoding,
		base64.RawStdEncoding,
		base64.URLEncoding,
		base64.RawURLEncoding,
	} {
		if data, err := encoding.DecodeString(value); err == nil {
			return data, nil
		}
	}
	return nil, errors.New("params.archive is not valid base64")
}
