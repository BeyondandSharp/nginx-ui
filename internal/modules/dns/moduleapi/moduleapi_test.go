package moduleapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/dns"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	certdns "github.com/0xJacky/Nginx-UI/internal/cert/dns"
)

const (
	dnsTestCryptoSecret = "4a82fe17c5aab629007462b303c367d2863b7db28b95c8f869f2f815672d41d8"
	fakeProviderCode    = "dns-moduleapi-fake"
	fakeProviderToken   = "moduleapi-secret"
)

// fakeProvider is the in-process DNS vendor the artifact test registers. It
// keeps records in memory so the migrated record routes can be exercised
// without a real provider API.
type fakeProvider struct {
	mu      sync.Mutex
	records map[string][]dns.Record
	nextID  int
}

func newFakeProvider() *fakeProvider {
	return &fakeProvider{records: map[string][]dns.Record{}, nextID: 1}
}

func (p *fakeProvider) reset(domain string, records ...dns.Record) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.records = map[string][]dns.Record{domain: records}
	p.nextID = len(records) + 1
}

func (p *fakeProvider) ListRecords(_ context.Context, domain string, filter dns.RecordFilter) ([]dns.Record, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	records := make([]dns.Record, 0, len(p.records[domain]))
	for _, record := range p.records[domain] {
		if filter.Type != "" && !strings.EqualFold(record.Type, filter.Type) {
			continue
		}
		records = append(records, record)
	}
	return records, nil
}

func (p *fakeProvider) CreateRecord(_ context.Context, domain string, input dns.RecordInput) (dns.Record, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	record := dns.Record{
		ID: fmt.Sprintf("fake-%d", p.nextID), Type: input.Type, Name: input.Name,
		Content: input.Content, TTL: input.TTL, Line: optionalString(input.Line),
	}
	p.nextID++
	p.records[domain] = append(p.records[domain], record)
	return record, nil
}

func (p *fakeProvider) UpdateRecord(_ context.Context, domain, recordID string, input dns.RecordInput) (dns.Record, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for index := range p.records[domain] {
		if p.records[domain][index].ID != recordID {
			continue
		}
		updated := p.records[domain][index]
		updated.Type = input.Type
		updated.Name = input.Name
		updated.Content = input.Content
		updated.TTL = input.TTL
		p.records[domain][index] = updated
		return updated, nil
	}
	return dns.Record{}, fmt.Errorf("record %s not found", recordID)
}

func (p *fakeProvider) DeleteRecord(_ context.Context, domain, recordID string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	records := p.records[domain][:0]
	for _, record := range p.records[domain] {
		if record.ID != recordID {
			records = append(records, record)
		}
	}
	p.records[domain] = records
	return nil
}

func (p *fakeProvider) ListRecordLines(context.Context, string) ([]dns.RecordLine, error) {
	return []dns.RecordLine{{Code: "default", Name: "Default"}}, nil
}

func optionalString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

var sharedFakeProvider = newFakeProvider()

func init() {
	dns.RegisterProvider(fakeProviderCode, func(*dns.Credential) (dns.Provider, error) {
		return sharedFakeProvider, nil
	})
}

// dnsFixture is one DNS credential and two domains plus the database the
// artifact opens from its own connection.
type dnsFixture struct {
	db       *gorm.DB
	domain   *model.DnsDomain
	empty    *model.DnsDomain
	domainID uint64
}

// newDNSFixture creates a file-backed database and app.ini, because the
// artifact opens the controller database itself instead of sharing the test
// process's in-memory connection. The crypto secret is set before the records
// are written so gorm's AES serializer encrypts the stored credential.
func newDNSFixture(t *testing.T) (*dnsFixture, string) {
	t.Helper()
	previousSecret := settings.CryptoSettings.Secret
	settings.CryptoSettings.Secret = dnsTestCryptoSecret
	t.Cleanup(func() { settings.CryptoSettings.Secret = previousSecret })

	dir := t.TempDir()
	confPath := filepath.Join(dir, "app.ini")
	require.NoError(t, os.WriteFile(confPath, []byte(`[app]
PageSize  = 10
JwtSecret = dns-moduleapi-test-secret

[server]
Host    = 127.0.0.1
Port    = 9000
RunMode = release

[database]
Name = dnsartifact

[crypto]
Secret = `+dnsTestCryptoSecret+`

[node]
Name = dns-moduleapi-test
Demo = false
`), 0o644))

	db, err := gorm.Open(sqlite.Open(filepath.Join(dir, "dnsartifact.db")), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.DnsCredential{}, &model.DnsDomain{}))

	credential := &model.DnsCredential{
		Name: "moduleapi-dns", Provider: "fake", ProviderCode: fakeProviderCode,
		Config: &certdns.Config{
			Name: "fake", Code: fakeProviderCode,
			Configuration: &certdns.Configuration{Credentials: map[string]string{"api_token": fakeProviderToken}},
		},
	}
	require.NoError(t, db.Create(credential).Error)
	// The record routes need a credential whose provider is registered but
	// whose configuration is complete; the second credential exists to prove a
	// missing provider configuration is a domain error, not a module error.
	emptyCredential := &model.DnsCredential{
		Name: "moduleapi-empty", Provider: "cloudflare", ProviderCode: "cloudflare",
		Config: &certdns.Config{
			Name: "cloudflare", Code: "cloudflare",
			Configuration: &certdns.Configuration{Credentials: map[string]string{}},
		},
	}
	require.NoError(t, db.Create(emptyCredential).Error)

	domain := &model.DnsDomain{
		Domain: "moduleapi.example.com", Description: "moduleapi",
		DnsCredentialID: credential.ID, Version: 1,
		DDNSConfig: &model.DDNSConfig{
			Enabled: true, IntervalSeconds: 300, IPVersion: dns.DDNSIPVersionIPv4IPv6,
			CleanupConflictingRecords: true,
			Targets:                   []model.DDNSRecordTarget{{ID: "rec-1", Name: "www", Type: "A"}},
		},
	}
	require.NoError(t, db.Create(domain).Error)
	empty := &model.DnsDomain{
		Domain: "moduleapi-empty.example.com", DnsCredentialID: emptyCredential.ID, Version: 1,
	}
	require.NoError(t, db.Create(empty).Error)

	sharedFakeProvider.reset(domain.Domain,
		dns.Record{ID: "rec-1", Type: "A", Name: "www", Content: "192.0.2.10", TTL: 300})
	return &dnsFixture{db: db, domain: domain, empty: empty, domainID: domain.ID}, confPath
}

// schemaSnapshot returns the schema rows of the fixture database. The artifact
// must leave them untouched: it opens the existing database and never runs a
// migration.
func schemaSnapshot(t *testing.T, db *gorm.DB) []string {
	t.Helper()
	var rows []struct {
		Type string
		Name string
		SQL  string
	}
	require.NoError(t, db.Raw("SELECT type, name, sql FROM sqlite_master ORDER BY type, name").Scan(&rows).Error)
	snapshot := make([]string, 0, len(rows))
	for _, row := range rows {
		snapshot = append(snapshot, row.Type+" "+row.Name+" "+row.SQL)
	}
	return snapshot
}

func TestNewRequiresAReadableConfiguration(t *testing.T) {
	_, err := New("")
	require.Error(t, err)
	require.Contains(t, err.Error(), ConfigPathEnv)

	_, err = New(filepath.Join(t.TempDir(), "missing.ini"))
	require.Error(t, err)
}

// TestServerServesTheDNSAPI proves the artifact process can answer the migrated
// domain, record and DDNS handlers from a copy of the controller database and
// app.ini.
func TestServerServesTheDNSAPI(t *testing.T) {
	fixture, confPath := newDNSFixture(t)
	before := schemaSnapshot(t, fixture.db)

	server, err := New(confPath)
	require.NoError(t, err)

	domainID := strconv.FormatUint(fixture.domainID, 10)

	list := server.Serve(context.Background(), Params{Method: http.MethodGet, Path: "/api/dns/domains"})
	require.Equal(t, http.StatusOK, list.Status, string(list.Body))
	require.Contains(t, list.ContentType, "application/json")
	var domainList struct {
		Data []struct {
			ID              uint64 `json:"id"`
			Domain          string `json:"domain"`
			DnsCredentialID uint64 `json:"dns_credential_id"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(list.Body, &domainList))
	require.Len(t, domainList.Data, 2)
	require.Equal(t, fixture.domain.Domain, domainList.Data[0].Domain)
	require.Equal(t, fixture.domain.DnsCredentialID, domainList.Data[0].DnsCredentialID)

	detail := server.Serve(context.Background(), Params{Method: http.MethodGet, Path: "/api/dns/domains/" + domainID})
	require.Equal(t, http.StatusOK, detail.Status, string(detail.Body))
	require.Contains(t, string(detail.Body), fixture.domain.Domain)
	require.Contains(t, string(detail.Body), fakeProviderToken)

	// A read-only service token keeps the domain but never receives the stored
	// credential values; the core forwards that rule as action data.
	readOnlyDetail := server.Serve(context.Background(), Params{
		Method: http.MethodGet, Path: "/api/dns/domains/" + domainID, ReadOnlyToken: true,
	})
	require.Equal(t, http.StatusOK, readOnlyDetail.Status, string(readOnlyDetail.Body))
	require.NotContains(t, string(readOnlyDetail.Body), fakeProviderToken)
	require.Contains(t, string(readOnlyDetail.Body), "api_token")

	readOnlyList := server.Serve(context.Background(), Params{
		Method: http.MethodGet, Path: "/api/dns/domains", ReadOnlyToken: true,
	})
	require.Equal(t, http.StatusOK, readOnlyList.Status, string(readOnlyList.Body))
	require.NotContains(t, string(readOnlyList.Body), fakeProviderToken)

	// A read-only token also stays outside the secure-session write gate.
	write := server.Serve(context.Background(), Params{
		Method: http.MethodPost, Path: "/api/dns/domains", Body: "{}", ReadOnlyToken: true,
	})
	require.Equal(t, http.StatusForbidden, write.Status, string(write.Body))
	require.JSONEq(t, `{"message":"Service token write scope is required"}`, string(write.Body))

	ddns := server.Serve(context.Background(), Params{Method: http.MethodGet, Path: "/api/dns/ddns"})
	require.Equal(t, http.StatusOK, ddns.Status, string(ddns.Body))
	var ddnsList struct {
		Data []struct {
			ID     uint64 `json:"id"`
			Domain string `json:"domain"`
			Config struct {
				Enabled bool `json:"enabled"`
			} `json:"config"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(ddns.Body, &ddnsList))
	require.NotEmpty(t, ddnsList.Data)
	require.Equal(t, fixture.domain.Domain, ddnsList.Data[0].Domain)
	require.True(t, ddnsList.Data[0].Config.Enabled)

	ddnsDetail := server.Serve(context.Background(), Params{
		Method: http.MethodGet, Path: "/api/dns/domains/" + domainID + "/ddns",
	})
	require.Equal(t, http.StatusOK, ddnsDetail.Status, string(ddnsDetail.Body))
	require.Contains(t, string(ddnsDetail.Body), "rec-1")

	// The record routes run against the provider registered in this process.
	records := server.Serve(context.Background(), Params{
		Method: http.MethodGet, Path: "/api/dns/domains/" + domainID + "/records",
	})
	require.Equal(t, http.StatusOK, records.Status, string(records.Body))
	require.Contains(t, string(records.Body), "rec-1")

	lines := server.Serve(context.Background(), Params{
		Method: http.MethodGet, Path: "/api/dns/domains/" + domainID + "/record-lines",
	})
	require.Equal(t, http.StatusOK, lines.Status, string(lines.Body))
	require.Contains(t, string(lines.Body), "default")

	recordBody := `{"type":"A","name":"artifact","content":"192.0.2.20","ttl":300}`
	created := server.Serve(context.Background(), Params{
		Method: http.MethodPost, Path: "/api/dns/domains/" + domainID + "/records", Body: recordBody,
	})
	require.Equal(t, http.StatusCreated, created.Status, string(created.Body))
	require.Contains(t, string(created.Body), "artifact")
	var createdRecord dns.Record
	require.NoError(t, json.Unmarshal(created.Body, &createdRecord))
	require.NotEmpty(t, createdRecord.ID)

	updated := server.Serve(context.Background(), Params{
		Method: http.MethodPut, Path: "/api/dns/domains/" + domainID + "/records/" + createdRecord.ID,
		Body: `{"type":"A","name":"artifact","content":"192.0.2.21","ttl":300}`,
	})
	require.Equal(t, http.StatusOK, updated.Status, string(updated.Body))
	require.Contains(t, string(updated.Body), "192.0.2.21")

	deleted := server.Serve(context.Background(), Params{
		Method: http.MethodDelete, Path: "/api/dns/domains/" + domainID + "/records/" + createdRecord.ID,
	})
	require.Equal(t, http.StatusNoContent, deleted.Status, string(deleted.Body))

	// A provider that is missing its configuration surfaces a domain error
	// instead of a module failure.
	emptyRecords := server.Serve(context.Background(), Params{
		Method: http.MethodGet,
		Path:   "/api/dns/domains/" + strconv.FormatUint(fixture.empty.ID, 10) + "/records",
	})
	require.NotEqual(t, http.StatusNotFound, emptyRecords.Status, string(emptyRecords.Body))
	require.Contains(t, string(emptyRecords.Body), "Invalid DNS credential configuration")

	// Disabling DDNS through the artifact persists the change.
	disabled := server.Serve(context.Background(), Params{
		Method: http.MethodPut, Path: "/api/dns/domains/" + domainID + "/ddns",
		Body: `{"enabled":false,"interval_seconds":300,"ip_version":"ipv4","cleanup_conflicting_records":true}`,
	})
	require.Equal(t, http.StatusOK, disabled.Status, string(disabled.Body))
	var stored model.DnsDomain
	require.NoError(t, fixture.db.Where("id = ?", fixture.domainID).First(&stored).Error)
	require.NotNil(t, stored.DDNSConfig)
	require.False(t, stored.DDNSConfig.Enabled)

	// The artifact applied no schema migration while serving the requests.
	require.Equal(t, before, schemaSnapshot(t, fixture.db))
}

// TestServerDoesNotMountTheChallengeRoutes keeps the DNS-01 challenge actions
// core-owned: the artifact engine answers 404 instead of running them.
func TestServerDoesNotMountTheChallengeRoutes(t *testing.T) {
	_, confPath := newDNSFixture(t)
	server, err := New(confPath)
	require.NoError(t, err)
	for _, action := range []string{"present", "cleanup", "check"} {
		response := server.Serve(context.Background(), Params{
			Method: http.MethodPost, Path: "/api/dns/challenge/" + action, Body: "{}",
		})
		require.Equal(t, http.StatusNotFound, response.Status, string(response.Body))
	}
}

// TestServerUnknownPathAnswersNotFound keeps a misrouted action from looking
// successful.
func TestServerUnknownPathAnswersNotFound(t *testing.T) {
	_, confPath := newDNSFixture(t)
	server, err := New(confPath)
	require.NoError(t, err)
	response := server.Serve(context.Background(), Params{Method: http.MethodGet, Path: "/api/dns/unknown"})
	require.Equal(t, http.StatusNotFound, response.Status, string(response.Body))
}
