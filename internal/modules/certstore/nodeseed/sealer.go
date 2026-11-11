package nodeseed

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"

	"github.com/0xJacky/Nginx-UI/settings"
)

// ErrSealerKeyUnavailable reports that the controller crypto secret is empty,
// so a node database sealing key cannot be derived.
var ErrSealerKeyUnavailable = errors.New("controller crypto secret is not configured")

// sealerKeyContext separates the node database sealing key from every other
// use of the controller crypto secret. Changing it invalidates the derived keys
// and therefore the certificate material already sealed on the nodes.
const sealerKeyContext = "nginx-ui/cert-store-node/sealer/v1"

// SealerKey returns the controller-scoped sealing key of one node database.
//
// The key is derived from the controller crypto secret with HMAC-SHA256 and a
// fixed domain-separation label, so it is deterministic: a seed written by one
// controller call can be read by a later renewal call without the controller
// persisting any per-node key. It is passed as the optional sealer_key action
// parameter of certs.seed and renewal.run, never written to the controller
// database and never stored in plaintext on a node. The returned value is the
// standard base64 encoding of the 32 raw key bytes.
//
// Only the local full core receives this key today: a runtime node keeps its
// own node database key (NGINX_UI_NODE_DB_KEY or the material migration key)
// and certificate material is never seeded to it from the controller.
//
// Rotating the controller crypto secret changes every derived key, so material
// sealed with the previous key can no longer be opened. The operator must
// re-seed the local node record (material migration) after such a rotation.
func SealerKey(nodeKey string) (string, error) {
	secret := strings.TrimSpace(settings.CryptoSettings.Secret)
	if secret == "" {
		return "", ErrSealerKeyUnavailable
	}
	mac := hmac.New(sha256.New, []byte(secret))
	// A NUL byte keeps the label and the node key unambiguous: no node key can
	// extend another key's context.
	_, _ = mac.Write([]byte(sealerKeyContext))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(nodeKey))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil)), nil
}

// SealerKeyForNodeID is SealerKey for a controller node id.
func SealerKeyForNodeID(nodeID uint64) (string, error) {
	return SealerKey(NodeKey(nodeID))
}
