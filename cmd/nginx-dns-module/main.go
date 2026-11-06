// Command nginx-dns-module provides runtime-node DNS diagnostics used by ACME
// DNS-01 workflows. Record creation itself is performed by the ACME module.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/dns"
	_ "github.com/0xJacky/Nginx-UI/internal/dns/providers/alidns"
	_ "github.com/0xJacky/Nginx-UI/internal/dns/providers/azuredns"
	_ "github.com/0xJacky/Nginx-UI/internal/dns/providers/cloudflare"
	_ "github.com/0xJacky/Nginx-UI/internal/dns/providers/huaweicloud"
	_ "github.com/0xJacky/Nginx-UI/internal/dns/providers/tencentcloud"
	"github.com/go-acme/lego/v5/challenge"
	dnsproviders "github.com/go-acme/lego/v5/providers/dns"
)

type request struct {
	Action string         `json:"action"`
	Params map[string]any `json:"params"`
}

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
	case "dns.resolve":
		return resolve(stringParam(req.Params, "name"))
	case "dns.txt":
		return txt(stringParam(req.Params, "name"))
	case "dns.check_txt":
		return checkTXT(stringParam(req.Params, "name"), stringParam(req.Params, "expected"))
	case "dns.records.list":
		return recordAction(req.Params, "list")
	case "dns.records.create":
		return recordAction(req.Params, "create")
	case "dns.records.update":
		return recordAction(req.Params, "update")
	case "dns.records.delete":
		return recordAction(req.Params, "delete")
	case "dns.records.lines":
		return recordLines(req.Params)
	case "dns.present":
		return providerAction(req.Params, true)
	case "dns.cleanup":
		return providerAction(req.Params, false)
	default:
		return map[string]any{"ok": false, "error": "unsupported action"}
	}
}

// resolver honours the module setting NGINX_UI_SETTING_RESOLVER so an operator
// can point diagnostics at a specific server instead of the system resolver.
func resolver() *net.Resolver {
	address := strings.TrimSpace(os.Getenv("NGINX_UI_SETTING_RESOLVER"))
	if address == "" {
		return net.DefaultResolver
	}
	if !strings.Contains(address, ":") {
		address = net.JoinHostPort(address, "53")
	}
	return &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			dialer := &net.Dialer{Timeout: 5 * time.Second}
			return dialer.DialContext(ctx, network, address)
		},
	}
}

func resolve(name string) map[string]any {
	if name == "" {
		return map[string]any{"ok": false, "error": "name is required"}
	}
	ctx := context.Background()
	lookup := resolver()
	result := map[string]any{"ok": true, "name": name}
	if addrs, err := lookup.LookupHost(ctx, name); err == nil {
		sort.Strings(addrs)
		result["addresses"] = addrs
	}
	if cname, err := lookup.LookupCNAME(ctx, name); err == nil {
		result["cname"] = cname
	}
	if ns, err := lookup.LookupNS(ctx, name); err == nil {
		values := make([]string, 0, len(ns))
		for _, item := range ns {
			values = append(values, item.Host)
		}
		sort.Strings(values)
		result["ns"] = values
	}
	if mx, err := lookup.LookupMX(ctx, name); err == nil {
		values := make([]string, 0, len(mx))
		for _, item := range mx {
			values = append(values, fmt.Sprintf("%d %s", item.Pref, item.Host))
		}
		result["mx"] = values
	}
	return result
}

func txt(name string) map[string]any {
	if name == "" {
		return map[string]any{"ok": false, "error": "name is required"}
	}
	records, err := resolver().LookupTXT(context.Background(), name)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	return map[string]any{"ok": true, "name": name, "records": records}
}

func checkTXT(name, expected string) map[string]any {
	if name == "" || expected == "" {
		return map[string]any{"ok": false, "error": "name and expected are required"}
	}
	deadline := time.Now().Add(15 * time.Second)
	for {
		records, err := resolver().LookupTXT(context.Background(), name)
		if err == nil {
			for _, record := range records {
				if strings.TrimSpace(record) == strings.TrimSpace(expected) {
					return map[string]any{"ok": true, "name": name, "matched": true, "records": records}
				}
			}
		}
		if time.Now().After(deadline) {
			return map[string]any{"ok": false, "name": name, "matched": false, "records": records, "error": "TXT record did not propagate"}
		}
		time.Sleep(time.Second)
	}
}

func stringParam(params map[string]any, key string) string {
	if value, ok := params[key].(string); ok {
		return strings.TrimSpace(value)
	}
	return ""
}

func write(value any) { _ = json.NewEncoder(os.Stdout).Encode(value) }

// providerAction delegates DNS record creation/removal to the selected lego
// DNS provider. Credentials are passed as environment variables per call.
func providerAction(params map[string]any, present bool) map[string]any {
	providerCode := stringParam(params, "dns_provider")
	domain := stringParam(params, "domain")
	token := stringParam(params, "token")
	keyAuth := stringParam(params, "key_auth")
	if providerCode == "" || domain == "" || token == "" || keyAuth == "" {
		return map[string]any{"ok": false, "error": "dns_provider, domain, token and key_auth are required"}
	}
	if env, ok := params["dns_env"].(map[string]any); ok {
		for key, value := range env {
			_ = os.Setenv(key, fmt.Sprint(value))
		}
	}
	provider, err := dnsproviders.NewDNSChallengeProviderByName(providerCode)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	var actionErr error
	if present {
		actionErr = provider.Present(context.Background(), domain, token, keyAuth)
	} else {
		actionErr = provider.CleanUp(context.Background(), domain, token, keyAuth)
	}
	if actionErr != nil {
		return map[string]any{"ok": false, "error": actionErr.Error()}
	}
	return map[string]any{"ok": true, "domain": domain, "present": present}
}

var _ challenge.Provider = nil

func recordProvider(params map[string]any) (dns.Provider, string, error) {
	code := stringParam(params, "provider_code")
	domainName := stringParam(params, "domain")
	if code == "" || domainName == "" {
		return nil, "", fmt.Errorf("provider_code and domain are required")
	}
	values := map[string]string{}
	if raw, ok := params["values"].(map[string]any); ok {
		for key, value := range raw {
			values[key] = fmt.Sprint(value)
		}
	}
	additional := map[string]string{}
	if raw, ok := params["additional"].(map[string]any); ok {
		for key, value := range raw {
			additional[key] = fmt.Sprint(value)
		}
	}
	provider, err := dns.NewProvider(code, &dns.Credential{Code: code, Values: values, Additional: additional})
	return provider, domainName, err
}

func recordAction(params map[string]any, action string) map[string]any {
	provider, domainName, err := recordProvider(params)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	recordID := stringParam(params, "record_id")
	input := dns.RecordInput{}
	if raw, ok := params["input"].(map[string]any); ok {
		data, _ := json.Marshal(raw)
		_ = json.Unmarshal(data, &input)
	}
	switch action {
	case "list":
		records, err := provider.ListRecords(context.Background(), domainName, dns.RecordFilter{Type: stringParam(params, "type"), Name: stringParam(params, "name")})
		if err != nil {
			return map[string]any{"ok": false, "error": err.Error()}
		}
		return map[string]any{"ok": true, "records": records}
	case "create":
		record, err := provider.CreateRecord(context.Background(), domainName, input)
		if err != nil {
			return map[string]any{"ok": false, "error": err.Error()}
		}
		return map[string]any{"ok": true, "record": record}
	case "update":
		record, err := provider.UpdateRecord(context.Background(), domainName, recordID, input)
		if err != nil {
			return map[string]any{"ok": false, "error": err.Error()}
		}
		return map[string]any{"ok": true, "record": record}
	case "delete":
		if err := provider.DeleteRecord(context.Background(), domainName, recordID); err != nil {
			return map[string]any{"ok": false, "error": err.Error()}
		}
		return map[string]any{"ok": true}
	}
	return map[string]any{"ok": false, "error": "unsupported action"}
}

func recordLines(params map[string]any) map[string]any {
	provider, domainName, err := recordProvider(params)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	lineProvider, ok := provider.(dns.RecordLineProvider)
	if !ok {
		return map[string]any{"ok": true, "lines": []dns.RecordLine{}}
	}
	lines, err := lineProvider.ListRecordLines(context.Background(), domainName)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	return map[string]any{"ok": true, "lines": lines}
}

func listRecords(params map[string]any) map[string]any {
	code := stringParam(params, "provider_code")
	domainName := stringParam(params, "domain")
	if code == "" || domainName == "" {
		return map[string]any{"ok": false, "error": "provider_code and domain are required"}
	}
	values := map[string]string{}
	if raw, ok := params["values"].(map[string]any); ok {
		for key, value := range raw {
			values[key] = fmt.Sprint(value)
		}
	}
	additional := map[string]string{}
	if raw, ok := params["additional"].(map[string]any); ok {
		for key, value := range raw {
			additional[key] = fmt.Sprint(value)
		}
	}
	provider, err := dns.NewProvider(code, &dns.Credential{Code: code, Values: values, Additional: additional})
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	filter := dns.RecordFilter{Type: stringParam(params, "type"), Name: stringParam(params, "name")}
	records, err := provider.ListRecords(context.Background(), domainName, filter)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	return map[string]any{"ok": true, "records": records}
}
