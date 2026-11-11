package certnode

import (
	"encoding/base64"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nodedb"
)

// ModuleName is the node module identity used in status output and by the
// controller-side seeder. The certificate shard itself owns the migration
// namespace "cert-store".
const ModuleName = "cert-store-node"

// Environment variables that locate the node database and its optional sealer
// key.
const (
	// EnvNodeDBRoot is the module data root that contains one directory per
	// node key.
	EnvNodeDBRoot = "NGINX_UI_NODE_DB_ROOT"
	// EnvNodeDBKey is the optional AES-256 sealer key, either 32 raw bytes or
	// its standard or URL-safe base64 encoding.
	EnvNodeDBKey = "NGINX_UI_NODE_DB_KEY"
)

// Config describes how to open one node's certificate database.
type Config struct {
	// Root is the module data root; the database lives at
	// <Root>/<NodeKey>/node.db.
	Root string
	// NodeKey is the decimal node identity, or "0" for the local full core.
	NodeKey string
	// Sealer protects certificate material. A nil Sealer disables material
	// writes and makes material reads fail with certshard.ErrNoSealer.
	Sealer nodedb.Sealer
	// Now overrides the node database clock. Nil uses time.Now.
	Now func() time.Time
}

// RootFromEnv returns the module data root from NGINX_UI_NODE_DB_ROOT. The
// variable is required: the module must never guess a database location.
func RootFromEnv(getenv func(string) string) (string, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	root := strings.TrimSpace(getenv(EnvNodeDBRoot))
	if root == "" {
		return "", fmt.Errorf("%s is required", EnvNodeDBRoot)
	}
	return root, nil
}

// DecodeSealerKey accepts a 32-byte raw AES-256 key or its standard or URL-safe
// base64 encoding and returns the 32 raw bytes.
func DecodeSealerKey(value string) ([]byte, error) {
	if len(value) == 32 {
		return []byte(value), nil
	}
	for _, encoding := range []*base64.Encoding{
		base64.StdEncoding,
		base64.RawStdEncoding,
		base64.URLEncoding,
		base64.RawURLEncoding,
	} {
		if decoded, err := encoding.DecodeString(value); err == nil && len(decoded) == 32 {
			return decoded, nil
		}
	}
	return nil, fmt.Errorf("%s must be 32 raw bytes or a base64-encoded 32-byte key", "sealer key")
}

// SealerFromParams resolves the optional sealer. The sealer_key action
// parameter takes precedence over NGINX_UI_NODE_DB_KEY; an empty value means no
// sealer and therefore no certificate material support.
func SealerFromParams(params map[string]any, getenv func(string) string) (nodedb.Sealer, error) {
	if params != nil {
		if raw, ok := params["sealer_key"]; ok && raw != nil {
			text, isText := raw.(string)
			if !isText {
				return nil, fmt.Errorf("params.sealer_key must be a string")
			}
			text = strings.TrimSpace(text)
			if text != "" {
				return sealerForKey(text, "params.sealer_key")
			}
		}
	}
	if getenv == nil {
		getenv = os.Getenv
	}
	value := strings.TrimSpace(getenv(EnvNodeDBKey))
	if value == "" {
		return nil, nil
	}
	return sealerForKey(value, EnvNodeDBKey)
}

// sealerForKey decodes one key value and builds the AES-256-GCM sealer.
func sealerForKey(value, source string) (nodedb.Sealer, error) {
	key, err := DecodeSealerKey(value)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", source, err)
	}
	sealer, err := nodedb.NewAESSealer(key)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", source, err)
	}
	return sealer, nil
}

// ConfigFromParams builds the database configuration from the action
// parameters and the module environment. The root is required, the node key
// falls back to NGINX_UI_NODE_KEY and then to "0", and the sealer falls back to
// NGINX_UI_NODE_DB_KEY.
func ConfigFromParams(params map[string]any, getenv func(string) string) (Config, error) {
	root, err := RootFromEnv(getenv)
	if err != nil {
		return Config{}, err
	}
	nodeKey, err := NodeKeyFromParamsEnv(params, getenv)
	if err != nil {
		return Config{}, err
	}
	sealer, err := SealerFromParams(params, getenv)
	if err != nil {
		return Config{}, err
	}
	return Config{Root: root, NodeKey: nodeKey, Sealer: sealer}, nil
}
