package cert

import (
	"context"
	"errors"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/model"
)

type replicaHarness struct {
	exported    bool
	certPath    string
	keyPath     string
	applied     []uint64
	appliedOps  []agentapi.FileOp
	exportError error
	applyError  error
	nodes       map[uint64]*model.Node
}

func (h *replicaHarness) install(t *testing.T) {
	t.Helper()
	original := nodeReplicaDependencies
	t.Cleanup(func() { nodeReplicaDependencies = original })
	nodeReplicaDependencies.export = func(_ context.Context, _ *model.Node, certPath, keyPath string) ([]byte, []byte, error) {
		h.exported = true
		h.certPath = certPath
		h.keyPath = keyPath
		if h.exportError != nil {
			return nil, nil, h.exportError
		}
		return []byte("CERT"), []byte("KEY"), nil
	}
	nodeReplicaDependencies.loadNode = func(id uint64) (*model.Node, error) {
		if node, ok := h.nodes[id]; ok {
			return node, nil
		}
		return nil, errors.New("node not found")
	}
	nodeReplicaDependencies.apply = func(_ context.Context, node *model.Node, ops []agentapi.FileOp) error {
		if h.applyError != nil {
			return h.applyError
		}
		h.applied = append(h.applied, node.ID)
		h.appliedOps = ops
		return nil
	}
}

func replicaCertificate() *model.Cert {
	return &model.Cert{
		Name:                  "replica-cert",
		SSLCertificatePath:    "/etc/nginx/ssl/example.com.crt",
		SSLCertificateKeyPath: "/etc/nginx/ssl/example.com.key",
		SyncNodeIds:           []uint64{8, 7, 9},
	}
}

func TestSyncNodeCertificateReplicasWritesExplicitReplicas(t *testing.T) {
	harness := &replicaHarness{nodes: map[uint64]*model.Node{
		8: {Model: model.Model{ID: 8}, Kind: model.NodeKindRuntime, Enabled: true},
		9: {Model: model.Model{ID: 9}, Kind: model.NodeKindRuntime, Enabled: false},
	}}
	harness.install(t)
	origin := &model.Node{Model: model.Model{ID: 7}, Kind: model.NodeKindRuntime, Enabled: true}

	if err := syncNodeCertificateReplicas(context.Background(), replicaCertificate(), origin); err != nil {
		t.Fatal(err)
	}
	if !harness.exported || harness.certPath != "/etc/nginx/ssl/example.com.crt" || harness.keyPath != "/etc/nginx/ssl/example.com.key" {
		t.Fatalf("unexpected export %v %q %q", harness.exported, harness.certPath, harness.keyPath)
	}
	if len(harness.applied) != 1 || harness.applied[0] != 8 {
		t.Fatalf("applied nodes = %v, want [8] (origin and disabled node skipped)", harness.applied)
	}
	if len(harness.appliedOps) != 2 || harness.appliedOps[0].Content != "CERT" || harness.appliedOps[1].Content != "KEY" {
		t.Fatalf("unexpected ops %+v", harness.appliedOps)
	}
	if harness.appliedOps[1].Mode != "0600" {
		t.Fatalf("private key mode = %q, want 0600", harness.appliedOps[1].Mode)
	}
}

func TestSyncNodeCertificateReplicasSkipsWithoutTargets(t *testing.T) {
	harness := &replicaHarness{nodes: map[uint64]*model.Node{}}
	harness.install(t)
	certModel := replicaCertificate()
	certModel.SyncNodeIds = nil
	if err := syncNodeCertificateReplicas(context.Background(), certModel,
		&model.Node{Model: model.Model{ID: 7}}); err != nil {
		t.Fatal(err)
	}
	if harness.exported {
		t.Fatal("no replica targets must not export material")
	}
}

func TestSyncNodeCertificateReplicasReportsFailures(t *testing.T) {
	harness := &replicaHarness{
		nodes: map[uint64]*model.Node{
			8: {Model: model.Model{ID: 8}, Kind: model.NodeKindRuntime, Enabled: true},
		},
		exportError: errors.New("export failed"),
	}
	harness.install(t)
	err := syncNodeCertificateReplicas(context.Background(), replicaCertificate(),
		&model.Node{Model: model.Model{ID: 7}})
	if err == nil || !errors.Is(err, harness.exportError) {
		t.Fatalf("expected the export error, got %v", err)
	}
	if len(harness.applied) != 0 {
		t.Fatal("a failed export must not write to replicas")
	}

	harness.exportError = nil
	harness.applyError = errors.New("apply failed")
	err = syncNodeCertificateReplicas(context.Background(), replicaCertificate(),
		&model.Node{Model: model.Model{ID: 7}})
	if err == nil {
		t.Fatal("expected the apply error")
	}
}
