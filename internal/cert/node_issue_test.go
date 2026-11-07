package cert

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/go-acme/lego/v5/certcrypto"
)

type nodeRenewalDeps struct {
	loadNode  func(id uint64) (*model.Node, error)
	newClient func(node *model.Node) (*agentclient.Client, error)
	certInfo  func(ctx context.Context, node *model.Node, client *agentclient.Client, certPath string) (*Info, *x509.Certificate, error)
	issue     func(ctx context.Context, node *model.Node, client *agentclient.Client, name string, payload *ConfigPayload, log *Logger) (*model.Cert, error)
}

func withNodeRenewalDeps(t *testing.T, deps nodeRenewalDeps) {
	t.Helper()
	original := nodeRenewalDependencies
	t.Cleanup(func() { nodeRenewalDependencies = original })
	if deps.loadNode != nil {
		nodeRenewalDependencies.loadNode = deps.loadNode
	}
	if deps.newClient != nil {
		nodeRenewalDependencies.newClient = deps.newClient
	}
	if deps.certInfo != nil {
		nodeRenewalDependencies.certInfo = deps.certInfo
	}
	if deps.issue != nil {
		nodeRenewalDependencies.issue = deps.issue
	}
}

func nodeCertificate(notAfter time.Time, notBefore time.Time) *model.Cert {
	return &model.Cert{
		Name: "node-cert", Filename: "node-cert.conf",
		Domains: []string{"example.com"}, ChallengeMethod: "http01",
		KeyType:               certcrypto.EC256,
		SSLCertificatePath:    "/etc/nginx/ssl/example.com.crt",
		SSLCertificateKeyPath: "/etc/nginx/ssl/example.com.key",
		IssueNodeID:           7,
	}
}

func testNodeCertificate(t *testing.T, notBefore, notAfter time.Time) *x509.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(42),
		Subject:               pkix.Name{CommonName: "example.com"},
		AuthorityKeyId:        []byte{1, 2, 3, 4},
		NotBefore:             notBefore,
		NotAfter:              notAfter,
		DNSNames:              []string{"example.com"},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return certificate
}

func TestRenewNodeCertificateSkipsWhenNotDue(t *testing.T) {
	notBefore := time.Now().Add(-90 * 24 * time.Hour)
	notAfter := time.Now().Add(90 * 24 * time.Hour)
	issued := false
	withNodeRenewalDeps(t, nodeRenewalDeps{
		loadNode: func(uint64) (*model.Node, error) {
			return &model.Node{Model: model.Model{ID: 7}, Kind: model.NodeKindRuntime, Enabled: true}, nil
		},
		newClient: func(*model.Node) (*agentclient.Client, error) { return nil, nil },
		certInfo: func(context.Context, *model.Node, *agentclient.Client, string) (*Info, *x509.Certificate, error) {
			return &Info{NotBefore: notBefore, NotAfter: notAfter}, testNodeCertificate(t, notBefore, notAfter), nil
		},
		issue: func(context.Context, *model.Node, *agentclient.Client, string, *ConfigPayload, *Logger) (*model.Cert, error) {
			issued = true
			return nil, nil
		},
	})

	renewed, err := renewNodeCertificate(nodeCertificate(notAfter, notBefore), NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	if renewed || issued {
		t.Fatal("a certificate far from expiry must not be renewed")
	}
}

func TestRenewNodeCertificateIssuesOnTheOriginNode(t *testing.T) {
	notBefore := time.Now().Add(-91 * 24 * time.Hour)
	notAfter := time.Now().Add(24 * time.Hour)
	var issuedName string
	var issuedPayload *ConfigPayload
	withNodeRenewalDeps(t, nodeRenewalDeps{
		loadNode: func(id uint64) (*model.Node, error) {
			return &model.Node{Model: model.Model{ID: id}, Kind: model.NodeKindRuntime, Enabled: true}, nil
		},
		newClient: func(*model.Node) (*agentclient.Client, error) { return nil, nil },
		certInfo: func(context.Context, *model.Node, *agentclient.Client, string) (*Info, *x509.Certificate, error) {
			return &Info{NotBefore: notBefore, NotAfter: notAfter}, testNodeCertificate(t, notBefore, notAfter), nil
		},
		issue: func(_ context.Context, _ *model.Node, _ *agentclient.Client, name string, payload *ConfigPayload, _ *Logger) (*model.Cert, error) {
			issuedName = name
			issuedPayload = payload
			return &model.Cert{}, nil
		},
	})

	renewed, err := renewNodeCertificate(nodeCertificate(notAfter, notBefore), NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	if !renewed {
		t.Fatal("a certificate near expiry must be renewed")
	}
	if issuedName != "node-cert.conf" {
		t.Fatalf("issued name = %q", issuedName)
	}
	if issuedPayload.SSLCertificatePath != "/etc/nginx/ssl/example.com.crt" ||
		issuedPayload.SSLCertificateKeyPath != "/etc/nginx/ssl/example.com.key" {
		t.Fatalf("the renewal payload did not reuse the recorded paths: %+v", issuedPayload)
	}
	if len(issuedPayload.ServerName) != 1 || issuedPayload.ServerName[0] != "example.com" {
		t.Fatalf("the renewal payload lost the domains: %+v", issuedPayload)
	}
}

func TestRenewNodeCertificateUsesARISchedule(t *testing.T) {
	now := time.Now()
	leaf := testNodeCertificate(t, now.Add(-2*time.Hour), now.Add(22*time.Hour))
	certModel := nodeCertificate(leaf.NotAfter, leaf.NotBefore)
	checkedAt := now
	nextRenewAt := now.Add(-time.Hour)
	certModel.LastRenewalInfoCheckAt = &checkedAt
	certModel.NextAutoRenewAt = &nextRenewAt
	certModel.AutoRenewScheduleFingerprint = certificateFingerprint(leaf)

	var issuedPayload *ConfigPayload
	withNodeRenewalDeps(t, nodeRenewalDeps{
		loadNode: func(id uint64) (*model.Node, error) {
			return &model.Node{Model: model.Model{ID: id}, Kind: model.NodeKindRuntime, Enabled: true}, nil
		},
		newClient: func(*model.Node) (*agentclient.Client, error) { return nil, nil },
		certInfo: func(context.Context, *model.Node, *agentclient.Client, string) (*Info, *x509.Certificate, error) {
			return certificateInfo(leaf), leaf, nil
		},
		issue: func(_ context.Context, _ *model.Node, _ *agentclient.Client, _ string, payload *ConfigPayload, _ *Logger) (*model.Cert, error) {
			issuedPayload = payload
			return &model.Cert{}, nil
		},
	})

	renewed, err := renewNodeCertificate(certModel, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	if !renewed || issuedPayload == nil {
		t.Fatal("a due ARI schedule must renew the certificate")
	}
	if issuedPayload.ReplacesCertID == "" {
		t.Fatal("a short-lived ARI renewal must carry the replaces certificate ID")
	}
}

func TestRenewNodeCertificateReportsNodeLoadFailure(t *testing.T) {
	withNodeRenewalDeps(t, nodeRenewalDeps{
		loadNode: func(uint64) (*model.Node, error) { return nil, errors.New("node is gone") },
	})
	_, err := renewNodeCertificate(nodeCertificate(time.Now().Add(time.Hour), time.Now().Add(-time.Hour)), NewLogger())
	if err == nil {
		t.Fatal("expected a node lookup error")
	}
}

func TestParseNodeCertificateWithPEM(t *testing.T) {
	leaf := testNodeCertificate(t, time.Now().Add(-time.Hour), time.Now().Add(24*time.Hour))
	der, err := pemEncodeCertificate(leaf)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{
		"ok": true, "cert_pem": string(der), "not_before": "2026-01-01T00:00:00Z", "not_after": "2026-04-01T00:00:00Z",
	})
	info, certificate, err := parseNodeCertificate(raw)
	if err != nil {
		t.Fatal(err)
	}
	if certificate == nil || !certificate.NotAfter.Equal(leaf.NotAfter) {
		t.Fatal("the leaf certificate was not parsed")
	}
	if !info.NotAfter.Equal(leaf.NotAfter) {
		t.Fatalf("not_after = %s", info.NotAfter)
	}
}

func TestParseNodeCertificateFallsBackToTimes(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{
		"ok": true, "not_before": "2026-01-01T00:00:00Z", "not_after": "2026-04-01T00:00:00Z",
	})
	info, certificate, err := parseNodeCertificate(raw)
	if err != nil {
		t.Fatal(err)
	}
	if certificate != nil {
		t.Fatal("an older node module has no certificate to return")
	}
	if info.NotAfter.Format(time.RFC3339) != "2026-04-01T00:00:00Z" {
		t.Fatalf("not_after = %s", info.NotAfter)
	}
	raw, _ = json.Marshal(map[string]any{"ok": false, "error": "missing certificate"})
	if _, _, err := parseNodeCertificate(raw); err == nil {
		t.Fatal("expected an error for a failed node response")
	}
}

func pemEncodeCertificate(certificate *x509.Certificate) ([]byte, error) {
	block := &pem.Block{Type: "CERTIFICATE", Bytes: certificate.Raw}
	return pem.EncodeToMemory(block), nil
}
