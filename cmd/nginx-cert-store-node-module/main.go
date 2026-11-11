// Command nginx-cert-store-node-module runs the certificate store node module:
// it owns the node certificate records, file metadata and sealed certificate
// material, and it answers the renewal-planning query the controller needs
// before renewing a certificate on the node.
//
// The binary speaks JSON-lines requests on stdin and JSON-lines responses on
// stdout, like the other node artifacts. It serves one request and exits unless
// NGINX_UI_MODULE_WORKER=1, in which case it keeps serving until stdin closes.
// Every failure is reported as {"ok":false,"error":"..."} and never panics.
//
// The node database lives at <NGINX_UI_NODE_DB_ROOT>/<node_key>/node.db. The
// node key comes from the node_key action parameter, then NGINX_UI_NODE_KEY,
// then "0" for the local full core. Certificate material is sealed with the
// key from the sealer_key action parameter or NGINX_UI_NODE_DB_KEY; without a
// key the metadata actions still work and a material write fails instead of
// storing plaintext.
//
// Actions:
//
//   - certs.seed: upsert the node slice. Parameters are node_key and
//     certificates [] with the record metadata, an optional legacy_id, files []
//     and optional material {private_key, certificate, issuer_certificate,
//     csr}. legacy_id is folded into payload.legacy_id as the transitional
//     controller integer id; uid stays the external identity. Records are
//     matched by uid first and by filename when the uid is empty; material is
//     sealed before it is stored and is never logged.
//   - certs.create: create one node certificate record. Parameters are node_key,
//     record {name, domains, filename, ssl_certificate_path,
//     ssl_certificate_key_path, auto_cert, challenge_method, profile, key_type,
//     issue_node_id, sync_node_ids, payload}, optional certificate_pem/key_pem
//     and allowed_roots. The node generates the uid and allocates the next
//     node-local legacy id from a metadata counter initialised from the highest
//     stored payload.legacy_id. When the PEM pair is supplied it is validated,
//     must match, and is written atomically under an allowed root. The response
//     is the created CertView and never carries certificate or key bytes.
//   - certs.update: replace the metadata of one record selected by uid or
//     legacy_id. The record fields are a full-field update mirroring the HTTP
//     modify route, the stored uid and legacy id are kept, and an optional PEM
//     pair replaces the recorded files atomically under allowed_roots and
//     refreshes the fingerprint and file metadata. A missing record reports the
//     stable certificate_not_found code. The response is the updated CertView.
//   - certs.list: list records with the filters uid, legacy_id, filename,
//     name_like, status, auto_cert and issue_node_id plus limit, offset,
//     order_by and desc. Every record carries uid and legacy_id.
//   - certs.get: read one record by uid, by filename, or by legacy_id as the
//     last fallback.
//   - certs.get_by_path: read the newest record configured for an
//     ssl_certificate path. A missing record is reported with the stable code
//     certificate_not_found, so the controller can fall back to the
//     directory-name pairing instead of failing the sync.
//   - certs.delete: delete one record by uid, filename or legacy_id, with an
//     optional if_version guard. delete_files with allowed_roots also removes
//     the recorded certificate and private-key files when they stay under one
//     of the roots, and removes a self-signed auto-cert directory whose two
//     files share it. The result carries uid, deleted_files, deleted_dir and
//     the skipped paths with their reasons; a missing record reports the
//     stable certificate_not_found code.
//   - certs.status: report the database path, counts, migration versions and
//     integrity.
//   - certs.material_status: report whether one record carries sealed material
//     plus its fingerprint, without decrypting the material. Parameters are
//     node_key and uid/filename/legacy_id. The controller uses it to decide
//     whether the D3 material migration still has to run before a renewal.
//   - certs.export: return the PEM certificate and, with include_key, the PEM
//     private key of one record. Parameters are node_key, uid/legacy_id and
//     include_key. The PEMs are read from the recorded ssl_certificate_path and
//     ssl_certificate_key_path files; sealed material is never read.
//   - renewal.plan: read the recorded certificate files on this node, parse
//     their x509 expiry and report due state, remaining days and a reason for
//     every unreadable file. Parameters are node_key, now (RFC 3339) and
//     renew_before_days.
//   - renewal.run: renew one certificate on this node with lego v5 using the
//     per-call capability {ca_dir, email, account_key_pem, registration,
//     proxy, challenge_method, http01/dns01 settings, preferred_chain,
//     must_staple, profile, bundle, enable_common_name}. Parameters are
//     node_key, uid/legacy_id/filename, capability, options {force,
//     renew_before_days}, sealer_key and now. The action writes the recorded
//     certificate and key files atomically, re-seals the material and returns
//     metadata only; the capability is never persisted.
//
// The controller-side seeder (internal/modules/certstore/nodeseed) sends
// certs.seed and reads certs.status through the node module runner. This binary
// does not wire controller HTTP routes or the renewal cron.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/0xJacky/Nginx-UI/internal/modules/certnode"
)

// envWorker selects the persistent JSON-lines worker mode.
const envWorker = "NGINX_UI_MODULE_WORKER"

// renewalRenewer is the ACME execution seam of renewal.run. It is the lego
// renewer in production; tests replace it with a fake so no live ACME server is
// needed.
var renewalRenewer certnode.Renewer = certnode.LegoRenewer{}

// request is one JSON-lines request from the module host.
type request struct {
	// Action is the capability action, for example "certs.seed".
	Action string `json:"action"`
	// Params carries the action parameters.
	Params map[string]any `json:"params"`
}

// main serves the module protocol until stdin closes or, in one-shot mode,
// until the first response has been written.
func main() {
	if err := run(os.Stdin, os.Stdout, os.Getenv); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// run serves the JSON-lines protocol. Worker mode keeps reading requests until
// stdin closes; one-shot mode serves exactly one request and returns. The
// environment lookup is injected so tests can control it.
func run(stdin io.Reader, stdout io.Writer, getenv func(string) string) error {
	scanner := bufio.NewScanner(stdin)
	scanner.Buffer(make([]byte, 64<<10), 32<<20)
	worker := getenv(envWorker) == "1"
	encoder := json.NewEncoder(stdout)
	for scanner.Scan() {
		var req request
		var response any
		if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
			response = failure("invalid request: " + err.Error())
		} else {
			response = handle(context.Background(), req, getenv)
		}
		if err := encoder.Encode(response); err != nil {
			return err
		}
		if !worker {
			return nil
		}
	}
	return scanner.Err()
}

// handle dispatches one request. A panic is converted into an error response so
// the module host always receives JSON.
func handle(ctx context.Context, req request, getenv func(string) string) (response any) {
	defer func() {
		if recovered := recover(); recovered != nil {
			response = failure(fmt.Sprintf("internal error: %v", recovered))
		}
	}()
	switch req.Action {
	case "certs.seed":
		return actionSeed(ctx, req.Params, getenv)
	case "certs.create":
		return actionCreate(ctx, req.Params, getenv)
	case "certs.update":
		return actionUpdate(ctx, req.Params, getenv)
	case "certs.list":
		return actionList(ctx, req.Params, getenv)
	case "certs.get":
		return actionGet(ctx, req.Params, getenv)
	case "certs.get_by_path":
		return actionGetByPath(ctx, req.Params, getenv)
	case "certs.delete":
		return actionDelete(ctx, req.Params, getenv)
	case "certs.status":
		return actionStatus(ctx, req.Params, getenv)
	case "certs.material_status":
		return actionMaterialStatus(ctx, req.Params, getenv)
	case "certs.export":
		return actionExport(ctx, req.Params, getenv)
	case "renewal.plan":
		return actionRenewalPlan(ctx, req.Params, getenv)
	case "renewal.run":
		return actionRenewalRun(ctx, req.Params, getenv)
	default:
		return failure("unsupported action " + req.Action)
	}
}

// openNode opens the node database described by the action parameters and the
// module environment. The caller owns the returned node.
func openNode(ctx context.Context, params map[string]any, getenv func(string) string) (*certnode.Node, error) {
	config, err := certnode.ConfigFromParams(params, getenv)
	if err != nil {
		return nil, err
	}
	return certnode.Open(ctx, config)
}

// actionSeed upserts the node certificate slice.
func actionSeed(ctx context.Context, params map[string]any, getenv func(string) string) any {
	var payload certnode.SeedPayload
	if err := certnode.DecodeParams(params, &payload); err != nil {
		return failure(err.Error())
	}
	node, err := openNode(ctx, params, getenv)
	if err != nil {
		return failure(err.Error())
	}
	defer node.Close()
	report, err := node.Seed(ctx, payload)
	if err != nil {
		return failure(err.Error())
	}
	return report
}

// actionCreate inserts one node certificate record and returns its CertView.
func actionCreate(ctx context.Context, params map[string]any, getenv func(string) string) any {
	var request certnode.CreateRequest
	if err := certnode.DecodeParams(params, &request); err != nil {
		return failure(err.Error())
	}
	node, err := openNode(ctx, params, getenv)
	if err != nil {
		return failure(err.Error())
	}
	defer node.Close()
	certificate, err := node.Create(ctx, request)
	if err != nil {
		return failure(err.Error())
	}
	return map[string]any{"ok": true, "certificate": certificate}
}

// actionUpdate replaces one node certificate record and returns its CertView. A
// missing record is reported with the stable certificate_not_found code so the
// controller can answer 404 without parsing the message.
func actionUpdate(ctx context.Context, params map[string]any, getenv func(string) string) any {
	var request certnode.UpdateRequest
	if err := certnode.DecodeParams(params, &request); err != nil {
		return failure(err.Error())
	}
	node, err := openNode(ctx, params, getenv)
	if err != nil {
		return failure(err.Error())
	}
	defer node.Close()
	certificate, err := node.Update(ctx, request)
	if err != nil {
		if certnode.IsNotFound(err) {
			return map[string]any{
				"ok":    false,
				"error": err.Error(),
				"code":  certnode.CodeCertificateNotFound,
			}
		}
		return failure(err.Error())
	}
	return map[string]any{"ok": true, "certificate": certificate}
}

// actionList returns one page of certificate records.
func actionList(ctx context.Context, params map[string]any, getenv func(string) string) any {
	var query certnode.ListQuery
	if err := certnode.DecodeParams(params, &query); err != nil {
		return failure(err.Error())
	}
	node, err := openNode(ctx, params, getenv)
	if err != nil {
		return failure(err.Error())
	}
	defer node.Close()
	certs, err := node.List(ctx, query)
	if err != nil {
		return failure(err.Error())
	}
	return map[string]any{
		"ok":           true,
		"certificates": certs,
		"count":        len(certs),
	}
}

// actionGet returns one certificate record.
func actionGet(ctx context.Context, params map[string]any, getenv func(string) string) any {
	var query certnode.GetQuery
	if err := certnode.DecodeParams(params, &query); err != nil {
		return failure(err.Error())
	}
	node, err := openNode(ctx, params, getenv)
	if err != nil {
		return failure(err.Error())
	}
	defer node.Close()
	cert, err := node.Get(ctx, query)
	if err != nil {
		return failure(err.Error())
	}
	return map[string]any{"ok": true, "certificate": cert}
}

// actionGetByPath returns the newest certificate record configured for an
// ssl_certificate path. A missing record is a normal outcome of the reader, so
// it is reported with certnode.CodeCertificateNotFound instead of a plain
// failure; the controller then falls back to the directory-name pairing.
func actionGetByPath(ctx context.Context, params map[string]any, getenv func(string) string) any {
	var query certnode.PathQuery
	if err := certnode.DecodeParams(params, &query); err != nil {
		return failure(err.Error())
	}
	node, err := openNode(ctx, params, getenv)
	if err != nil {
		return failure(err.Error())
	}
	defer node.Close()
	cert, err := node.GetByPath(ctx, query)
	if err != nil {
		if certnode.IsNotFound(err) {
			return map[string]any{
				"ok":    false,
				"error": err.Error(),
				"code":  certnode.CodeCertificateNotFound,
			}
		}
		return failure(err.Error())
	}
	return map[string]any{"ok": true, "certificate": cert}
}

// actionMaterialStatus reports whether a record carries sealed material
// without decrypting it.
func actionMaterialStatus(ctx context.Context, params map[string]any, getenv func(string) string) any {
	var query certnode.GetQuery
	if err := certnode.DecodeParams(params, &query); err != nil {
		return failure(err.Error())
	}
	node, err := openNode(ctx, params, getenv)
	if err != nil {
		return failure(err.Error())
	}
	defer node.Close()
	status, err := node.MaterialStatus(ctx, query)
	if err != nil {
		return failure(err.Error())
	}
	return map[string]any{"ok": true, "status": status}
}

// actionExport returns the PEM certificate and optional private key of one
// record. The PEMs are read from the recorded certificate files and never from
// the sealed material.
func actionExport(ctx context.Context, params map[string]any, getenv func(string) string) any {
	var query certnode.ExportQuery
	if err := certnode.DecodeParams(params, &query); err != nil {
		return failure(err.Error())
	}
	node, err := openNode(ctx, params, getenv)
	if err != nil {
		return failure(err.Error())
	}
	defer node.Close()
	result, err := node.Export(ctx, query)
	if err != nil {
		return failure(err.Error())
	}
	return result
}

// actionDelete removes one certificate record and, when asked, the files it
// records. A missing record is reported with the stable certificate_not_found
// code so the controller can answer 404 without parsing the message.
func actionDelete(ctx context.Context, params map[string]any, getenv func(string) string) any {
	var query certnode.DeleteQuery
	if err := certnode.DecodeParams(params, &query); err != nil {
		return failure(err.Error())
	}
	node, err := openNode(ctx, params, getenv)
	if err != nil {
		return failure(err.Error())
	}
	defer node.Close()
	result, err := node.Delete(ctx, query)
	if err != nil {
		if certnode.IsNotFound(err) {
			return map[string]any{
				"ok":    false,
				"error": err.Error(),
				"code":  certnode.CodeCertificateNotFound,
			}
		}
		return failure(err.Error())
	}
	return result
}

// actionStatus reports the node database state.
func actionStatus(ctx context.Context, params map[string]any, getenv func(string) string) any {
	node, err := openNode(ctx, params, getenv)
	if err != nil {
		return failure(err.Error())
	}
	defer node.Close()
	status, err := node.Status(ctx)
	if err != nil {
		return failure(err.Error())
	}
	return status
}

// actionRenewalPlan computes the renewal plan from the node certificate files.
func actionRenewalPlan(ctx context.Context, params map[string]any, getenv func(string) string) any {
	options, err := certnode.ParseRenewalPlanOptions(params)
	if err != nil {
		return failure(err.Error())
	}
	node, err := openNode(ctx, params, getenv)
	if err != nil {
		return failure(err.Error())
	}
	defer node.Close()
	plan, err := node.RenewalPlan(ctx, options)
	if err != nil {
		return failure(err.Error())
	}
	return plan
}

// actionRenewalRun executes one ACME renewal on the node.
func actionRenewalRun(ctx context.Context, params map[string]any, getenv func(string) string) any {
	renewalParams, err := certnode.ParseRenewalRunParams(params)
	if err != nil {
		return failure(err.Error())
	}
	node, err := openNode(ctx, params, getenv)
	if err != nil {
		return failure(err.Error())
	}
	defer node.Close()
	report, err := node.RenewalRunWith(ctx, renewalParams, renewalRenewer)
	if err != nil {
		return failure(err.Error())
	}
	return report
}

// failure builds the error envelope of the protocol.
func failure(message string) map[string]any {
	return map[string]any{"ok": false, "error": message}
}
