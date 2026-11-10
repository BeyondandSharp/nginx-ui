package nodeserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// DefaultNodeKey is the node key of the local full core. It matches the
// existing IssueNodeID == 0 convention.
const DefaultNodeKey = "0"

// EnvNodeKey carries the node key when the host does not pass it in the action
// parameters.
const EnvNodeKey = "NGINX_UI_NODE_KEY"

// ErrInvalidNodeKey reports a node key that cannot be used as a data directory
// name. The node key is an opaque identity, never a path: only decimal digits
// are accepted so a caller cannot escape the node database root.
var ErrInvalidNodeKey = errors.New("invalid node key")

// NormalizeNodeKey converts one raw node key to its canonical decimal form. It
// accepts a JSON string or an integral JSON number because the controller
// dispatches the parameter as a decimal string while tests and older clients
// may send a number. A nil or empty value means DefaultNodeKey.
func NormalizeNodeKey(raw any) (string, error) {
	switch value := raw.(type) {
	case nil:
		return DefaultNodeKey, nil
	case string:
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			return DefaultNodeKey, nil
		}
		return normalizeNodeKeyString(trimmed)
	case json.Number:
		return normalizeNodeKeyString(value.String())
	case float64:
		return normalizeNodeKeyNumber(value)
	case float32:
		return normalizeNodeKeyNumber(float64(value))
	case int:
		if value < 0 {
			return "", fmt.Errorf("%w: %d", ErrInvalidNodeKey, value)
		}
		return strconv.Itoa(value), nil
	case int32:
		return NormalizeNodeKey(int64(value))
	case int64:
		if value < 0 {
			return "", fmt.Errorf("%w: %d", ErrInvalidNodeKey, value)
		}
		return strconv.FormatInt(value, 10), nil
	case uint:
		return strconv.FormatUint(uint64(value), 10), nil
	case uint32:
		return strconv.FormatUint(uint64(value), 10), nil
	case uint64:
		return strconv.FormatUint(value, 10), nil
	default:
		return "", fmt.Errorf("%w: unsupported type %T", ErrInvalidNodeKey, raw)
	}
}

// normalizeNodeKeyNumber accepts an integral JSON number. Fractional values
// cannot name a node directory.
func normalizeNodeKeyNumber(value float64) (string, error) {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return "", fmt.Errorf("%w: %v", ErrInvalidNodeKey, value)
	}
	if value < 0 || value != math.Trunc(value) {
		return "", fmt.Errorf("%w: %v", ErrInvalidNodeKey, value)
	}
	// A node key is a 64-bit decimal identity; beyond 2^53 a float64 cannot
	// represent every integer, so refuse instead of silently rounding.
	if value > 1<<53 {
		return "", fmt.Errorf("%w: %v", ErrInvalidNodeKey, value)
	}
	return strconv.FormatUint(uint64(value), 10), nil
}

// normalizeNodeKeyString accepts a decimal string and returns it without
// leading zeros. Only ASCII digits are accepted.
func normalizeNodeKeyString(value string) (string, error) {
	for _, char := range value {
		if char < '0' || char > '9' {
			return "", fmt.Errorf("%w: %q", ErrInvalidNodeKey, value)
		}
	}
	parsed, err := strconv.ParseUint(value, 10, 64)
	if err != nil {
		return "", fmt.Errorf("%w: %q", ErrInvalidNodeKey, value)
	}
	return strconv.FormatUint(parsed, 10), nil
}

// NodeKeyFromParams resolves the node_key action parameter. A missing
// parameter means DefaultNodeKey.
func NodeKeyFromParams(params map[string]any) (string, error) {
	if params == nil {
		return DefaultNodeKey, nil
	}
	return NormalizeNodeKey(params["node_key"])
}

// NodeKeyFromParamsEnv resolves the node_key action parameter and falls back to
// NGINX_UI_NODE_KEY, then DefaultNodeKey. The module host exports the
// environment value when the whole process serves one node.
func NodeKeyFromParamsEnv(params map[string]any, getenv func(string) string) (string, error) {
	if params != nil {
		if raw, ok := params["node_key"]; ok && raw != nil {
			if text, isText := raw.(string); !isText || strings.TrimSpace(text) != "" {
				return NormalizeNodeKey(raw)
			}
		}
	}
	if getenv != nil {
		if value := strings.TrimSpace(getenv(EnvNodeKey)); value != "" {
			return NormalizeNodeKey(value)
		}
	}
	return DefaultNodeKey, nil
}
