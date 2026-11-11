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
//     certificates [] with the record metadata, files [] and optional material
//     {private_key, certificate, issuer_certificate, csr}. Records are matched
//     by uid first and by filename when the uid is empty; material is sealed
//     before it is stored and is never logged.
//   - certs.list: list records with the filters uid, filename, name_like,
//     status, auto_cert and issue_node_id plus limit, offset, order_by and
//     desc.
//   - certs.get: read one record by uid, or by filename as a fallback.
//   - certs.delete: delete one record by uid, or by filename, with an optional
//     if_version guard.
//   - certs.status: report the database path, counts, migration versions and
//     integrity.
//   - renewal.plan: read the recorded certificate files on this node, parse
//     their x509 expiry and report due state, remaining days and a reason for
//     every unreadable file. Parameters are node_key, now (RFC 3339) and
//     renew_before_days.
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
	case "certs.list":
		return actionList(ctx, req.Params, getenv)
	case "certs.get":
		return actionGet(ctx, req.Params, getenv)
	case "certs.delete":
		return actionDelete(ctx, req.Params, getenv)
	case "certs.status":
		return actionStatus(ctx, req.Params, getenv)
	case "renewal.plan":
		return actionRenewalPlan(ctx, req.Params, getenv)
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

// actionDelete removes one certificate record.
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
	uid, err := node.Delete(ctx, query)
	if err != nil {
		return failure(err.Error())
	}
	return map[string]any{"ok": true, "uid": uid}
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

// failure builds the error envelope of the protocol.
func failure(message string) map[string]any {
	return map[string]any{"ok": false, "error": message}
}
