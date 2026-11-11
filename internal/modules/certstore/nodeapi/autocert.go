package nodeapi

import (
	"context"
	"errors"
	"fmt"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/model"
)

const (
	// autoCertScanPageSize is the page length of the auto-cert scan. It is the
	// module's storage page cap, so a scan needs one certs.list call per 500
	// auto-cert records of a node.
	autoCertScanPageSize = scanPageSize
	// maxAutoCertScanPages bounds an auto-cert scan. A node with more records
	// fails with ErrAutoCertScanLimit instead of returning a truncated list.
	maxAutoCertScanPages = 20
)

// ErrAutoCertScanLimit reports that the auto-cert scan exceeded the adapter
// bound. The node list action serves the auto_cert filter page by page; a node
// with more than maxAutoCertScanPages pages needs a module-side total or a
// larger bound.
var ErrAutoCertScanLimit = errors.New("auto-cert scan limit exceeded")

// ListAutoCert reads every auto-cert certificate record of the selected node.
//
// The scan asks certs.list for the module-side auto_cert filter page by page and
// stops at the first partial page. A module that ignores the filter is answered
// defensively: only records that report the enabled auto-cert state are
// returned, so the renewal cron never renews a record the operator switched
// off. The mapped records carry the payload references the renewal capability
// needs (dns_credential_id and acme_user_id), so the caller can dispatch a
// renewal without reading any controller certificate row. The returned slice is
// never nil.
func ListAutoCert(ctx context.Context, node *model.Node, client *agentclient.Client) ([]Certificate, error) {
	return defaultClient.ListAutoCert(ctx, node, client)
}

// ListAutoCert reads every auto-cert certificate record of the selected node.
func (c *Client) ListAutoCert(ctx context.Context, node *model.Node, client *agentclient.Client) ([]Certificate, error) {
	if c == nil {
		return nil, errors.New("certificate node api client is nil")
	}
	nodeKey, err := c.prepare(ctx, node, client)
	if err != nil {
		return nil, err
	}
	certificates := make([]Certificate, 0)
	for page := 0; page < maxAutoCertScanPages; page++ {
		params := listParams(nodeKey, "", autoCertScanPageSize, page*autoCertScanPageSize)
		params["auto_cert"] = model.AutoCertEnabled
		raw, err := c.run.Run(ctx, node, client, ModuleName, ActionList, params)
		if err != nil {
			return nil, fmt.Errorf("list auto-cert certificates on node %s: %w", nodeKey, err)
		}
		data, _, err := decodeList(raw, nodeKey)
		if err != nil {
			return nil, err
		}
		for _, certificate := range data {
			if certificate.AutoCert != model.AutoCertEnabled {
				// A module that ignores the auto_cert filter must not widen the
				// node-only renewal pass.
				continue
			}
			certificates = append(certificates, certificate)
		}
		if len(data) < autoCertScanPageSize {
			return certificates, nil
		}
	}
	return nil, fmt.Errorf("%w: more than %d auto-cert records on node %s",
		ErrAutoCertScanLimit, maxAutoCertScanPages*autoCertScanPageSize, nodeKey)
}
