// Command nginx-acme-module orders and writes certificates on a runtime node.
// It is optional: the controller passes the ACME account, DNS credentials and
// output paths, and the module performs the challenge locally.
package main

import (
	"bufio"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-acme/lego/v5/acme"
	"github.com/go-acme/lego/v5/certcrypto"
	"github.com/go-acme/lego/v5/certificate"
	"github.com/go-acme/lego/v5/challenge/http01"
	"github.com/go-acme/lego/v5/lego"
	dnsproviders "github.com/go-acme/lego/v5/providers/dns"
	"github.com/go-acme/lego/v5/registration"
)

type request struct {
	Action string         `json:"action"`
	Params map[string]any `json:"params"`
}

type acmeAccount struct {
	Email        string
	Key          crypto.Signer
	Registration *acme.ExtendedAccount
}

func (a *acmeAccount) GetEmail() string                       { return a.Email }
func (a *acmeAccount) GetPrivateKey() crypto.Signer           { return a.Key }
func (a *acmeAccount) GetRegistration() *acme.ExtendedAccount { return a.Registration }

func main() {
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64<<10), 8<<20)
	worker := os.Getenv("NGINX_UI_MODULE_WORKER") == "1"
	for scanner.Scan() {
		var req request
		if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
			write(map[string]any{"ok": false, "error": err.Error()})
		} else {
			write(handle(req))
		}
		if !worker {
			return
		}
	}
}

func handle(req request) map[string]any {
	switch req.Action {
	case "acme.register":
		out, err := register(req.Params)
		if err != nil {
			return map[string]any{"ok": false, "error": err.Error()}
		}
		return out
	case "acme.rotate_key":
		out, err := rotateKey(req.Params)
		if err != nil {
			return map[string]any{"ok": false, "error": err.Error()}
		}
		return out
	case "acme.cert_info":
		out, err := certInfo(req.Params)
		if err != nil {
			return map[string]any{"ok": false, "error": err.Error()}
		}
		return out
	case "acme.export_material":
		out, err := exportMaterial(req.Params)
		if err != nil {
			return map[string]any{"ok": false, "error": err.Error()}
		}
		return out
	case "acme.issue":
		out, err := issue(req.Params)
		if err != nil {
			return map[string]any{"ok": false, "error": err.Error()}
		}
		return out
	default:
		return map[string]any{"ok": false, "error": "unsupported action: " + req.Action}
	}
}

func register(params map[string]any) (map[string]any, error) {
	privateKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	user := &acmeAccount{Email: stringParam(params, "email"), Key: privateKey}
	config := lego.NewConfig(user)
	if ca := stringParam(params, "ca_dir"); ca != "" {
		config.CADirURL = ca
	}
	if proxy := stringParam(params, "proxy"); proxy != "" && config.HTTPClient != nil {
		proxyURL, err := url.Parse(proxy)
		if err != nil {
			return nil, err
		}
		config.HTTPClient.Transport = &http.Transport{Proxy: http.ProxyURL(proxyURL)}
	}
	client, err := lego.NewClient(config)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	options := registration.RegisterOptions{TermsOfServiceAgreed: true}
	var reg *acme.ExtendedAccount
	if eabID := stringParam(params, "eab_key_id"); eabID != "" {
		reg, err = client.Registration.RegisterWithExternalAccountBinding(ctx, registration.RegisterEABOptions{
			TermsOfServiceAgreed: true, Kid: eabID, HmacEncoded: stringParam(params, "eab_hmac_key"),
		})
	} else {
		reg, err = client.Registration.Register(ctx, options)
	}
	if err != nil {
		return nil, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(privateKey)
	if err != nil {
		return nil, err
	}
	registrationJSON, _ := json.Marshal(reg)
	return map[string]any{
		"ok":           true,
		"key_pem":      string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})),
		"registration": string(registrationJSON),
	}, nil
}

// certInfo reports the validity window of a certificate on this node. The
// controller uses it to decide whether a node-issued certificate is due for
// renewal without copying the material off the node.
func certInfo(params map[string]any) (map[string]any, error) {
	path := stringParam(params, "cert_path")
	if path == "" {
		return nil, fmt.Errorf("cert_path is required")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, fmt.Errorf("parse certificate: no PEM block found")
	}
	certificate, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"ok":         true,
		"not_before": certificate.NotBefore.UTC().Format(time.RFC3339),
		"not_after":  certificate.NotAfter.UTC().Format(time.RFC3339),
		// The controller needs the leaf certificate to run ARI scheduling for
		// short-lived certificates. The key never leaves the node.
		"cert_pem": string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificate.Raw})),
	}, nil
}

// exportMaterial returns the certificate and key for a replica node. The
// controller only calls it after a renewal on the origin node, uses the
// sensitive action path so parameters are not audited, and writes the material
// to the replicas' own paths.
func exportMaterial(params map[string]any) (map[string]any, error) {
	certPath := stringParam(params, "cert_path")
	keyPath := stringParam(params, "key_path")
	if certPath == "" || keyPath == "" {
		return nil, fmt.Errorf("cert_path and key_path are required")
	}
	certPEM, err := os.ReadFile(certPath)
	if err != nil {
		return nil, fmt.Errorf("read certificate: %w", err)
	}
	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, fmt.Errorf("read key: %w", err)
	}
	return map[string]any{
		"ok":       true,
		"cert_pem": string(certPEM),
		"key_pem":  string(keyPEM),
	}, nil
}

// rotateKey changes the account key with the CA. The controller sends the
// current key and registration, and receives the new key with an unchanged
// registration.
func rotateKey(params map[string]any) (map[string]any, error) {
	keyPEM := stringParam(params, "account_key_pem")
	signer, err := certcrypto.ParsePEMPrivateKey([]byte(keyPEM))
	if err != nil {
		return nil, fmt.Errorf("parse account key: %w", err)
	}
	user := &acmeAccount{Email: stringParam(params, "email"), Key: signer}
	if raw := stringParam(params, "registration"); raw != "" {
		user.Registration = &acme.ExtendedAccount{}
		if err := json.Unmarshal([]byte(raw), user.Registration); err != nil {
			return nil, fmt.Errorf("parse registration: %w", err)
		}
	}
	if user.Registration == nil || user.Registration.Location == "" {
		return nil, fmt.Errorf("ACME account is not registered")
	}
	config := lego.NewConfig(user)
	if ca := stringParam(params, "ca_dir"); ca != "" {
		config.CADirURL = ca
	}
	if proxy := stringParam(params, "proxy"); proxy != "" && config.HTTPClient != nil {
		proxyURL, err := url.Parse(proxy)
		if err != nil {
			return nil, err
		}
		config.HTTPClient.Transport = &http.Transport{Proxy: http.ProxyURL(proxyURL)}
	}
	client, err := lego.NewClient(config)
	if err != nil {
		return nil, err
	}
	newKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := client.Registration.KeyRollover(ctx, newKey); err != nil {
		return nil, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(newKey)
	if err != nil {
		return nil, err
	}
	registrationJSON, _ := json.Marshal(user.Registration)
	return map[string]any{
		"ok":           true,
		"key_pem":      string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})),
		"registration": string(registrationJSON),
	}, nil
}

func issue(params map[string]any) (map[string]any, error) {
	domains := stringSlice(params["domains"])
	if len(domains) == 0 {
		return nil, fmt.Errorf("domains are required")
	}
	keyPEM := stringParam(params, "account_key_pem")
	signer, err := certcrypto.ParsePEMPrivateKey([]byte(keyPEM))
	if err != nil {
		return nil, fmt.Errorf("parse account key: %w", err)
	}
	var reg *acme.ExtendedAccount
	if raw := stringParam(params, "registration"); raw != "" {
		reg = &acme.ExtendedAccount{}
		if err := json.Unmarshal([]byte(raw), reg); err != nil {
			return nil, fmt.Errorf("parse registration: %w", err)
		}
	}
	user := &acmeAccount{Email: stringParam(params, "email"), Key: signer, Registration: reg}
	config := lego.NewConfig(user)
	if ca := stringParam(params, "ca_dir"); ca != "" {
		config.CADirURL = ca
	}
	client, err := lego.NewClient(config)
	if err != nil {
		return nil, fmt.Errorf("new lego client: %w", err)
	}
	switch strings.ToLower(stringParam(params, "challenge_method")) {
	case "dns01", "dns":
		providerName := stringParam(params, "dns_provider")
		if env, ok := params["dns_env"].(map[string]any); ok {
			for key, value := range env {
				_ = os.Setenv(key, fmt.Sprint(value))
			}
		}
		provider, err := dnsproviders.NewDNSChallengeProviderByName(providerName)
		if err != nil {
			return nil, fmt.Errorf("dns provider: %w", err)
		}
		if err := client.Challenge.SetDNS01Provider(provider); err != nil {
			return nil, err
		}
	case "http01", "http":
		port := stringParam(params, "http_port")
		if port == "" {
			port = "80"
		}
		if err := client.Challenge.SetHTTP01Provider(http01.NewProviderServer("", port)); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("unsupported challenge method")
	}
	keyType := certcrypto.EC256
	if value := stringParam(params, "key_type"); value != "" {
		if parsed, ok := certcrypto.KeyType(value), true; ok {
			keyType = parsed
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	result, err := client.Certificate.Obtain(ctx, certificate.ObtainRequest{
		Domains: domains, Bundle: boolParam(params, "bundle"),
		MustStaple: boolParam(params, "must_staple"), KeyType: keyType,
		PreferredChain:   stringParam(params, "preferred_chain"),
		EnableCommonName: boolParam(params, "enable_common_name"),
	})
	if err != nil {
		return nil, fmt.Errorf("obtain certificate: %w", err)
	}
	_ = ctx
	certPath := stringParam(params, "cert_path")
	keyPath := stringParam(params, "key_path")
	if certPath == "" || keyPath == "" {
		return nil, fmt.Errorf("cert_path and key_path are required")
	}
	if err := os.MkdirAll(filepath.Dir(certPath), 0o755); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(keyPath), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(certPath, result.Certificate, 0o644); err != nil {
		return nil, err
	}
	if err := os.WriteFile(keyPath, result.PrivateKey, 0o600); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "cert_path": certPath, "key_path": keyPath, "cert_url": result.CertURL}, nil
}

func stringParam(params map[string]any, key string) string {
	if value, ok := params[key].(string); ok {
		return strings.TrimSpace(value)
	}
	return ""
}
func boolParam(params map[string]any, key string) bool {
	value, _ := params[key].(bool)
	return value
}
func stringSlice(value any) []string {
	raw, _ := value.([]any)
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if text, ok := item.(string); ok && strings.TrimSpace(text) != "" {
			out = append(out, strings.TrimSpace(text))
		}
	}
	return out
}
func fail(message string) { write(map[string]any{"ok": false, "error": message}) }
func write(value any)     { _ = json.NewEncoder(os.Stdout).Encode(value) }

var _ registration.User = (*acmeAccount)(nil)
