package dnsmodule

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/samber/lo"
	"github.com/spf13/cast"
	"github.com/uozi-tech/cosy"
	cosyModel "github.com/uozi-tech/cosy/model"
	cosySettings "github.com/uozi-tech/cosy/settings"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	certdns "github.com/0xJacky/Nginx-UI/internal/cert/dns"
	"github.com/0xJacky/Nginx-UI/internal/cron"
	dnsService "github.com/0xJacky/Nginx-UI/internal/dns"
	internalmcp "github.com/0xJacky/Nginx-UI/internal/mcp"
	dnsstore "github.com/0xJacky/Nginx-UI/internal/modules/dns/store"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/0xJacky/Nginx-UI/model"
)

func ListDomains(c *gin.Context) {
	page := cast.ToInt(c.Query("page"))
	if page < 1 {
		page = 1
	}
	pageSize := cosySettings.AppSettings.PageSize
	if raw := c.Query("page_size"); raw != "" {
		if parsed := cast.ToInt(raw); parsed > 0 {
			pageSize = parsed
		}
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	values := c.QueryArray("domain[]")
	if len(values) == 0 {
		if single := c.Query("domain"); single != "" {
			values = []string{single}
		}
	}
	domains, total, err := dnsstore.List(c.Request.Context(), page, pageSize, dnsstore.Filters{
		DescriptionLike: c.Query("description"), DomainTerms: expandDomainSearchTerms(values),
	})
	if isDnsStorageUnavailable(err) {
		legacyListDomains(c)
		return
	}
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	var data any = domains
	if internalmcp.IsReadOnlyServiceTokenRequest(c) {
		redacted := make([]model.DnsDomain, 0, len(domains))
		for index := range domains {
			redacted = append(redacted, redactDomainCredential(&domains[index]))
		}
		data = redacted
	}
	c.JSON(http.StatusOK, cosyModel.DataList{
		Data: data,
		Pagination: cosyModel.Pagination{
			Total: total, PerPage: pageSize, CurrentPage: page,
			TotalPages: cosyModel.TotalPage(total, pageSize),
		},
	})
}

func legacyListDomains(c *gin.Context) {
	core := cosy.Core[model.DnsDomain](c).
		SetPreloads("DnsCredential").
		SetFussy("description").
		GormScope(domainSearchScope(c))
	if internalmcp.IsReadOnlyServiceTokenRequest(c) {
		core.SetTransformer(redactDomainCredential)
	}
	core.PagingList()
}

func isDnsStorageUnavailable(err error) bool {
	return errors.Is(err, dnsstore.ErrUnavailable) || errors.Is(err, dnsstore.ErrDisabled)
}

// redactDomainCredential hides the preloaded provider credential values from
// read-only service tokens. Both maps are redacted because several providers
// keep secrets such as session tokens among their optional settings. The
// credential's name, provider and the setting keys stay readable.
func redactDomainCredential(domain *model.DnsDomain) model.DnsDomain {
	redacted := *domain
	if domain.DnsCredential == nil || domain.DnsCredential.Config == nil ||
		domain.DnsCredential.Config.Configuration == nil {
		return redacted
	}
	credential := *domain.DnsCredential
	providerConfig := *credential.Config
	providerConfig.Configuration = &certdns.Configuration{
		Credentials: internalmcp.RedactValues(providerConfig.Configuration.Credentials),
		Additional:  internalmcp.RedactValues(providerConfig.Configuration.Additional),
	}
	credential.Config = &providerConfig
	redacted.DnsCredential = &credential
	return redacted
}

// domainSearchScope filters the domain column the way cosy's fuzzy search does,
// and additionally matches the punycode spelling of a term entered in Unicode.
// Domains are persisted as punycode, so a search for "例" would otherwise never
// match the stored "xn--fsq.example.com" the list renders as "例.example.com".
//
// The term is read from the request here rather than rewritten before cosy runs
// because authentication middleware has already populated gin's query cache by
// then, which would silently discard an edit to the raw query string.
func domainSearchScope(c *gin.Context) func(tx *gorm.DB) *gorm.DB {
	return func(tx *gorm.DB) *gorm.DB {
		values := c.QueryArray("domain[]")
		if len(values) == 0 {
			if single := c.Query("domain"); single != "" {
				values = []string{single}
			}
		}

		terms := expandDomainSearchTerms(values)
		if len(terms) == 0 {
			return tx
		}

		stmt := tx.Statement
		var column strings.Builder
		stmt.QuoteTo(&column, clause.Column{Table: stmt.Table, Name: "domain"})
		column.WriteString(fuzzyLikeClause())

		// A fresh builder off the same session groups the alternatives into a single
		// parenthesised OR, leaving any other filter on the query untouched.
		db := tx.Session(&gorm.Session{NewDB: true})
		for _, term := range terms {
			db = db.Or(column.String(), "%"+term+"%")
		}

		return tx.Where(db)
	}
}

// expandDomainSearchTerms returns each search term together with its punycode
// spelling, skipping blanks and duplicates. A partial term converts too: "例"
// becomes "xn--fsq", which still matches "xn--fsq.example.com" under a LIKE.
func expandDomainSearchTerms(values []string) []string {
	terms := make([]string, 0, len(values)*2)
	for _, value := range values {
		if value == "" {
			continue
		}
		if !slices.Contains(terms, value) {
			terms = append(terms, value)
		}
		if ascii := dnsService.ToASCIIName(value); ascii != "" && !slices.Contains(terms, ascii) {
			terms = append(terms, ascii)
		}
	}
	return terms
}

// fuzzyLikeClause mirrors the dialect handling of cosy's own fuzzy filter.
func fuzzyLikeClause() string {
	if cosyModel.DialectName() == "postgres" {
		return " ILIKE ?"
	}
	return " LIKE ?"
}

func GetDomain(c *gin.Context) {
	id := cast.ToUint64(c.Param("id"))
	domain, err := dnsstore.Get(c.Request.Context(), id)
	if isDnsStorageUnavailable(err) {
		core := cosy.Core[model.DnsDomain](c).SetPreloads("DnsCredential")
		if internalmcp.IsReadOnlyServiceTokenRequest(c) {
			core.SetTransformer(redactDomainCredential)
		}
		core.Get()
		return
	}
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	if internalmcp.IsReadOnlyServiceTokenRequest(c) {
		c.JSON(http.StatusOK, redactDomainCredential(domain))
		return
	}
	c.JSON(http.StatusOK, domain)
}

type domainPayload struct {
	Domain          string `json:"domain" binding:"required"`
	Description     string `json:"description"`
	DnsCredentialID uint64 `json:"dns_credential_id" binding:"required"`
}

func CreateDomain(c *gin.Context) {
	var payload domainPayload
	if !cosy.BindAndValid(c, &payload) {
		return
	}
	domain, ok := prepareDomain(c, payload, 0)
	if !ok {
		return
	}
	created, err := dnsstore.PutDnsDomain(c.Request.Context(), domain)
	if isDnsStorageUnavailable(err) {
		db := model.UseDB()
		if db == nil {
			cosy.ErrHandler(c, errors.New("database is not initialized"))
			return
		}
		if err := db.Create(domain).Error; err != nil {
			cosy.ErrHandler(c, err)
			return
		}
		c.JSON(http.StatusOK, domain)
		return
	}
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	c.JSON(http.StatusOK, created)
}

func UpdateDomain(c *gin.Context) {
	var payload domainPayload
	if !cosy.BindAndValid(c, &payload) {
		return
	}
	id := cast.ToUint64(c.Param("id"))
	existing, err := dnsstore.Get(c.Request.Context(), id)
	if isDnsStorageUnavailable(err) {
		legacyUpdateDomain(c, id, payload)
		return
	}
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	prepared, ok := prepareDomain(c, payload, existing.ID)
	if !ok {
		return
	}
	existing.Domain = prepared.Domain
	existing.Description = prepared.Description
	existing.DnsCredentialID = prepared.DnsCredentialID
	updated, err := dnsstore.PutDnsDomain(c.Request.Context(), existing)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	c.JSON(http.StatusOK, updated)
}

func prepareDomain(c *gin.Context, payload domainPayload, excludeID uint64) (*model.DnsDomain, bool) {
	normalized, err := dnsService.NormalizeDomain(payload.Domain)
	if err != nil {
		cosy.ErrHandler(c, err)
		return nil, false
	}
	credential, err := dnsService.LoadCredential(c.Request.Context(), payload.DnsCredentialID)
	if err != nil {
		cosy.ErrHandler(c, err)
		return nil, false
	}
	if err := dnsService.EnsureDomainUnique(c.Request.Context(), normalized, credential.ID, excludeID); err != nil {
		cosy.ErrHandler(c, err)
		return nil, false
	}
	return &model.DnsDomain{
		Domain: normalized, Description: strings.TrimSpace(payload.Description),
		DnsCredentialID: credential.ID,
	}, true
}

func legacyUpdateDomain(c *gin.Context, id uint64, payload domainPayload) {
	prepared, ok := prepareDomain(c, payload, id)
	if !ok {
		return
	}
	db := model.UseDB()
	if db == nil {
		cosy.ErrHandler(c, errors.New("database is not initialized"))
		return
	}
	var existing model.DnsDomain
	if err := db.First(&existing, id).Error; err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	existing.Domain = prepared.Domain
	existing.Description = prepared.Description
	existing.DnsCredentialID = prepared.DnsCredentialID
	if err := db.Save(&existing).Error; err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	c.JSON(http.StatusOK, &existing)
}

func DeleteDomain(c *gin.Context) {
	id := cast.ToUint64(c.Param("id"))
	err := dnsstore.DeleteDnsDomain(c.Request.Context(), id)
	if isDnsStorageUnavailable(err) {
		cosy.Core[model.DnsDomain](c).Destroy()
		return
	}
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func ListRecords(c *gin.Context) {
	domainID := cast.ToUint64(c.Param("id"))
	var params recordListQuery
	_ = c.ShouldBindQuery(&params)

	providerParams, ok := dnsRecordParams(c, domainID)
	if !ok {
		return
	}
	providerParams["type"] = params.Type
	providerParams["name"] = params.Name
	raw, moduleErr := dnsRecordModule(c, providerParams, "dns.records.list")
	if moduleErr == nil {
		var result struct {
			OK      bool                `json:"ok"`
			Error   string              `json:"error"`
			Records []dnsService.Record `json:"records"`
		}
		if err := json.Unmarshal(raw, &result); err != nil {
			writeDNSRecordError(c, err)
			return
		}
		if !result.OK {
			c.JSON(http.StatusBadRequest, gin.H{"message": result.Error})
			return
		}
		c.JSON(http.StatusOK, paginateRecordList(result.Records, params))
		return
	}
	if !errors.Is(moduleErr, errDNSModuleUnavailable) {
		writeDNSRecordError(c, moduleErr)
		return
	}

	svc := dnsService.NewService()
	records, err := svc.ListRecords(
		c.Request.Context(),
		domainID,
		dnsService.RecordListOptions{
			Filter: dnsService.RecordFilter{
				Type: params.Type,
				Name: params.Name,
			},
		},
	)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}

	c.JSON(http.StatusOK, paginateRecordList(records, params))
}

func ListRecordLines(c *gin.Context) {
	domainID := cast.ToUint64(c.Param("id"))
	params, ok := dnsRecordParams(c, domainID)
	if !ok {
		return
	}
	raw, moduleErr := dnsRecordModule(c, params, "dns.records.lines")
	if moduleErr == nil {
		var result struct {
			OK    bool                    `json:"ok"`
			Error string                  `json:"error"`
			Lines []dnsService.RecordLine `json:"lines"`
		}
		if err := json.Unmarshal(raw, &result); err != nil {
			writeDNSRecordError(c, err)
			return
		}
		if !result.OK {
			c.JSON(http.StatusBadRequest, gin.H{"message": result.Error})
			return
		}
		c.JSON(http.StatusOK, gin.H{"data": result.Lines})
		return
	}
	if !errors.Is(moduleErr, errDNSModuleUnavailable) {
		writeDNSRecordError(c, moduleErr)
		return
	}

	svc := dnsService.NewService()
	lines, err := svc.ListRecordLines(c.Request.Context(), domainID)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": lines})
}

var errDNSModuleUnavailable = errors.New("dns module is unavailable")

// dnsRecordParams builds the provider parameters for a domain from its stored
// credential. The credential values travel to the module with the action, so
// a module never reads the core database.
func dnsRecordParams(c *gin.Context, domainID uint64) (map[string]any, bool) {
	var domain model.DnsDomain
	if err := model.UseDB().Preload("DnsCredential").Where("id = ?", domainID).First(&domain).Error; err != nil {
		cosy.ErrHandler(c, err)
		return nil, false
	}
	credential := domain.DnsCredential
	if credential == nil || credential.Config == nil || credential.Config.Configuration == nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "DNS credential is missing"})
		return nil, false
	}
	return map[string]any{
		"provider_code": credential.ProviderCode, "domain": domain.Domain,
		"values":     credential.Config.Configuration.Credentials,
		"additional": credential.Config.Configuration.Additional,
	}, true
}

// dnsRecordModule runs a record action on the DNS module of the selected node.
// errDNSModuleUnavailable tells a local core to use the in-process service.
func dnsRecordModule(c *gin.Context, params map[string]any, action string) (json.RawMessage, error) {
	node, client, err := nodemodule.Target(c)
	if err != nil {
		return nil, err
	}
	if err := nodemodule.Ensure(c.Request.Context(), node, client, "dns-node"); err != nil {
		if nodemodule.IsRemote(node) {
			return nil, err
		}
		return nil, errDNSModuleUnavailable
	}
	return nodemodule.RunWith(c.Request.Context(), node, client, "dns-node", action, params, nodemodule.Options{Sensitive: true})
}

func writeDNSRecordError(c *gin.Context, err error) {
	c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
}

func paginateRecordList(records []dnsService.Record, params recordListQuery) gin.H {
	page := lo.If(params.Page < 1, 1).Else(params.Page)
	perPage := lo.If(params.PerPage <= 0, 50).Else(params.PerPage)
	total := len(records)
	start := max((page-1)*perPage, 0)
	end := min(start+perPage, total)
	paged := []dnsService.Record{}
	if total > 0 && start < total {
		paged = records[start:end]
	}
	return gin.H{"data": paged, "pagination": buildPagination(page, perPage, int64(total))}
}

func CreateRecord(c *gin.Context) {
	domainID := cast.ToUint64(c.Param("id"))
	var payload recordRequest
	if !cosy.BindAndValid(c, &payload) {
		return
	}
	input, _ := json.Marshal(toRecordInput(payload))
	var mapped map[string]any
	_ = json.Unmarshal(input, &mapped)

	params, ok := dnsRecordParams(c, domainID)
	if !ok {
		return
	}
	params["input"] = mapped
	raw, moduleErr := dnsRecordModule(c, params, "dns.records.create")
	if moduleErr == nil {
		var result struct {
			OK     bool              `json:"ok"`
			Error  string            `json:"error"`
			Record dnsService.Record `json:"record"`
		}
		if err := json.Unmarshal(raw, &result); err != nil {
			writeDNSRecordError(c, err)
			return
		}
		if !result.OK {
			c.JSON(http.StatusBadRequest, gin.H{"message": result.Error})
			return
		}
		c.JSON(http.StatusCreated, result.Record)
		return
	}
	if !errors.Is(moduleErr, errDNSModuleUnavailable) {
		writeDNSRecordError(c, moduleErr)
		return
	}

	svc := dnsService.NewService()
	record, err := svc.CreateRecord(c.Request.Context(), domainID, toRecordInput(payload))
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}

	c.JSON(http.StatusCreated, record)
}

func UpdateRecord(c *gin.Context) {
	domainID := cast.ToUint64(c.Param("id"))
	recordID := c.Param("record_id")

	var payload recordRequest
	if !cosy.BindAndValid(c, &payload) {
		return
	}
	input, _ := json.Marshal(toRecordInput(payload))
	var mapped map[string]any
	_ = json.Unmarshal(input, &mapped)

	params, ok := dnsRecordParams(c, domainID)
	if !ok {
		return
	}
	params["input"] = mapped
	params["record_id"] = recordID
	raw, moduleErr := dnsRecordModule(c, params, "dns.records.update")
	if moduleErr == nil {
		var result struct {
			OK     bool              `json:"ok"`
			Error  string            `json:"error"`
			Record dnsService.Record `json:"record"`
		}
		if err := json.Unmarshal(raw, &result); err != nil {
			writeDNSRecordError(c, err)
			return
		}
		if !result.OK {
			c.JSON(http.StatusBadRequest, gin.H{"message": result.Error})
			return
		}
		c.JSON(http.StatusOK, result.Record)
		return
	}
	if !errors.Is(moduleErr, errDNSModuleUnavailable) {
		writeDNSRecordError(c, moduleErr)
		return
	}

	svc := dnsService.NewService()
	record, err := svc.UpdateRecord(c.Request.Context(), domainID, recordID, toRecordInput(payload))
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}

	c.JSON(http.StatusOK, record)
}

func DeleteRecord(c *gin.Context) {
	domainID := cast.ToUint64(c.Param("id"))
	recordID := c.Param("record_id")

	params, ok := dnsRecordParams(c, domainID)
	if !ok {
		return
	}
	params["record_id"] = recordID
	raw, moduleErr := dnsRecordModule(c, params, "dns.records.delete")
	if moduleErr == nil {
		var result struct {
			OK    bool   `json:"ok"`
			Error string `json:"error"`
		}
		if err := json.Unmarshal(raw, &result); err != nil {
			writeDNSRecordError(c, err)
			return
		}
		if !result.OK {
			c.JSON(http.StatusBadRequest, gin.H{"message": result.Error})
			return
		}
		c.Status(http.StatusNoContent)
		return
	}
	if !errors.Is(moduleErr, errDNSModuleUnavailable) {
		writeDNSRecordError(c, moduleErr)
		return
	}

	svc := dnsService.NewService()
	if err := svc.DeleteRecord(c.Request.Context(), domainID, recordID); err != nil {
		cosy.ErrHandler(c, err)
		return
	}

	c.Status(http.StatusNoContent)
}

// GetDDNSConfig returns the DDNS configuration for a domain.
func GetDDNSConfig(c *gin.Context) {
	domainID := cast.ToUint64(c.Param("id"))
	svc := dnsService.NewService()

	cfg, err := svc.GetDDNSConfig(c.Request.Context(), domainID)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}

	c.JSON(http.StatusOK, toDDNSResponse(cfg))
}

// ListDDNSConfig returns DDNS overview for all domains.
func ListDDNSConfig(c *gin.Context) {
	ctx := c.Request.Context()
	domains, err := dnsService.ListDDNSDomains(ctx)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}

	items := make([]ddnsDomainItem, 0, len(domains))
	for _, domain := range domains {
		cfg := domain.DDNSConfig
		if cfg == nil {
			cfg = &model.DDNSConfig{
				Enabled:                   false,
				IntervalSeconds:           dnsService.DefaultDDNSInterval(),
				IPVersion:                 dnsService.DDNSIPVersionIPv4IPv6,
				CleanupConflictingRecords: true,
				Targets:                   []model.DDNSRecordTarget{},
			}
		} else if cfg.IntervalSeconds <= 0 {
			cfg.IntervalSeconds = dnsService.DefaultDDNSInterval()
		}

		credName := ""
		credProvider := ""
		if domain.DnsCredential != nil {
			credName = domain.DnsCredential.Name
			credProvider = domain.DnsCredential.Provider
		}

		item := ddnsDomainItem{
			ID:                 domain.ID,
			Domain:             domain.Domain,
			CredentialName:     credName,
			CredentialProvider: credProvider,
			Config:             toDDNSResponse(cfg),
		}
		items = append(items, item)
	}

	c.JSON(http.StatusOK, gin.H{
		"data": items,
	})
}

// UpdateDDNSConfig updates DDNS settings for a domain and restarts its schedule.
func UpdateDDNSConfig(c *gin.Context) {
	domainID := cast.ToUint64(c.Param("id"))

	var payload ddnsConfigRequest
	if !cosy.BindAndValid(c, &payload) {
		return
	}

	if payload.Enabled && len(payload.RecordIDs) == 0 {
		cosy.ErrHandler(c, dnsService.ErrDDNSTargetRequired)
		return
	}

	svc := dnsService.NewService()
	result, err := svc.UpdateDDNSConfigWithDetails(c.Request.Context(), domainID, dnsService.DDNSUpdateInput{
		Enabled:                   payload.Enabled,
		IntervalSeconds:           payload.IntervalSeconds,
		IPVersion:                 payload.IPVersion,
		CleanupConflictingRecords: payload.CleanupConflictingRecords,
		RecordIDs:                 payload.RecordIDs,
	})
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	cfg := result.Config

	if cfg.Enabled {
		if err := cron.AddOrUpdateDDNSJob(domainID, cfg.IntervalSeconds); err != nil {
			cosy.ErrHandler(c, err)
			return
		}
	} else {
		if err := cron.RemoveDDNSJob(domainID); err != nil {
			cosy.ErrHandler(c, err)
			return
		}
	}

	resp := toDDNSResponse(cfg)
	for _, deleted := range result.DeletedRecords {
		resp.DeletedRecords = append(resp.DeletedRecords, ddnsRecordTarget{
			ID:   deleted.ID,
			Name: deleted.Name,
			Type: deleted.Type,
		})
	}

	c.JSON(http.StatusOK, resp)
}

// DeleteDDNSConfig removes DDNS settings for a domain and stops its schedule.
func DeleteDDNSConfig(c *gin.Context) {
	domainID := cast.ToUint64(c.Param("id"))

	svc := dnsService.NewService()
	if err := svc.DeleteDDNSConfig(c.Request.Context(), domainID); err != nil {
		cosy.ErrHandler(c, err)
		return
	}

	if err := cron.RemoveDDNSJob(domainID); err != nil {
		cosy.ErrHandler(c, err)
		return
	}

	c.Status(http.StatusNoContent)
}

func buildPagination(page, perPage int, total int64) model.Pagination {
	page = lo.If(page < 1, 1).Else(page)
	perPage = lo.If(perPage <= 0, 50).Else(perPage)

	totalPages := total / cast.ToInt64(perPage)
	if total%cast.ToInt64(perPage) != 0 {
		totalPages++
	}

	return model.Pagination{
		Total:       total,
		PerPage:     perPage,
		CurrentPage: page,
		TotalPages:  totalPages,
	}
}

func domainMutationHook(svc *dnsService.Service, isUpdate bool) func(ctx *cosy.Ctx[model.DnsDomain]) {
	return func(ctx *cosy.Ctx[model.DnsDomain]) {
		normalized, err := dnsService.NormalizeDomain(ctx.Model.Domain)
		if err != nil {
			ctx.AbortWithError(err)
			return
		}

		credential, err := dnsService.LoadCredential(ctx.Request.Context(), ctx.Model.DnsCredentialID)
		if err != nil {
			ctx.AbortWithError(err)
			return
		}

		excludeID := uint64(0)
		if isUpdate {
			if ctx.ID == 0 {
				ctx.ID = ctx.GetParamID()
			}
			excludeID = ctx.ID
		}

		if err := dnsService.EnsureDomainUnique(ctx.Request.Context(), normalized, credential.ID, excludeID); err != nil {
			ctx.AbortWithError(err)
			return
		}

		ctx.Model.Domain = normalized
		ctx.Model.Description = strings.TrimSpace(ctx.Model.Description)
		ctx.Model.DnsCredentialID = credential.ID
	}
}
