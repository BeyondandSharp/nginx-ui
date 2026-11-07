package cert

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/nodeexec"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/0xJacky/Nginx-UI/internal/notification"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/uozi-tech/cosy/logger"
)

// nodeReplicaDependencies are seams for the replica sync orchestration.
var nodeReplicaDependencies = struct {
	export   func(ctx context.Context, node *model.Node, certPath, keyPath string) ([]byte, []byte, error)
	loadNode func(id uint64) (*model.Node, error)
	apply    func(ctx context.Context, node *model.Node, ops []agentapi.FileOp) error
}{
	export:   exportNodeMaterial,
	loadNode: loadReplicaNode,
	apply:    applyNodeFiles,
}

func loadReplicaNode(id uint64) (*model.Node, error) {
	n := query.Node
	return n.Where(n.ID.Eq(id)).First()
}

// exportNodeMaterial reads the renewed certificate and key from the origin
// node. The action is sensitive so its parameters are not audited.
func exportNodeMaterial(ctx context.Context, node *model.Node, certPath, keyPath string) ([]byte, []byte, error) {
	client, err := agentclient.New(node)
	if err != nil {
		return nil, nil, err
	}
	raw, err := nodemodule.RunWith(ctx, node, client, "acme-node", "acme.export_material", map[string]any{
		"cert_path": certPath, "key_path": keyPath,
	}, nodemodule.Options{Sensitive: true})
	if err != nil {
		return nil, nil, err
	}
	var result struct {
		OK      bool   `json:"ok"`
		Error   string `json:"error"`
		CertPEM string `json:"cert_pem"`
		KeyPEM  string `json:"key_pem"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, nil, err
	}
	if !result.OK {
		return nil, nil, errors.New(result.Error)
	}
	if result.CertPEM == "" || result.KeyPEM == "" {
		return nil, nil, errors.New("node returned empty certificate material")
	}
	return []byte(result.CertPEM), []byte(result.KeyPEM), nil
}

// applyNodeFiles writes the material to a replica and reloads its nginx.
func applyNodeFiles(ctx context.Context, node *model.Node, ops []agentapi.FileOp) error {
	target, err := nodeexec.New(node)
	if err != nil {
		return err
	}
	if !target.IsRuntime() {
		return fmt.Errorf("node %d is not a runtime agent", node.ID)
	}
	_, err = target.Apply(ctx, ops, true, true)
	return err
}

// syncNodeCertificateReplicas copies renewed material from the origin node to
// the explicit SyncNodeIds replicas. Nodes that reference the certificate
// without being listed are not discovered yet, and the origin node is skipped.
func syncNodeCertificateReplicas(ctx context.Context, certModel *model.Cert, origin *model.Node) error {
	if certModel == nil || origin == nil || len(certModel.SyncNodeIds) == 0 {
		return nil
	}
	if certModel.SSLCertificatePath == "" || certModel.SSLCertificateKeyPath == "" {
		return errors.New("certificate paths are empty")
	}
	certPEM, keyPEM, err := nodeReplicaDependencies.export(ctx, origin, certModel.SSLCertificatePath, certModel.SSLCertificateKeyPath)
	if err != nil {
		return fmt.Errorf("export certificate from node %d: %w", origin.ID, err)
	}
	ops := []agentapi.FileOp{
		{Type: agentapi.OpWrite, Path: certModel.SSLCertificatePath, Content: string(certPEM), Mode: "0644"},
		{Type: agentapi.OpWrite, Path: certModel.SSLCertificateKeyPath, Content: string(keyPEM), Mode: "0600"},
	}
	var errs []error
	for _, id := range certModel.SyncNodeIds {
		if id == origin.ID {
			continue
		}
		node, err := nodeReplicaDependencies.loadNode(id)
		if err != nil {
			errs = append(errs, fmt.Errorf("load replica node %d: %w", id, err))
			continue
		}
		if !node.Enabled {
			logger.Warnf("Skip certificate replica node %d: node is disabled", id)
			continue
		}
		if err := nodeReplicaDependencies.apply(ctx, node, ops); err != nil {
			errs = append(errs, fmt.Errorf("write certificate to node %d: %w", id, err))
			continue
		}
		logger.Infof("Synced renewed certificate %s to node %d", getAutoRenewTargetName(certModel), id)
	}
	return errors.Join(errs...)
}

// syncRenewedNodeCertificate reports replica failures without failing the
// renewal that already succeeded on the origin node.
func syncRenewedNodeCertificate(ctx context.Context, certModel *model.Cert, origin *model.Node) {
	if err := syncNodeCertificateReplicas(ctx, certModel, origin); err != nil {
		logger.Errorf("Sync renewed certificate %s: %v", getAutoRenewTargetName(certModel), err)
		notification.Error("Sync Certificate Error", err.Error(), nil)
	}
}
