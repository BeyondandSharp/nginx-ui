package acme

import (
	"net/http"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/cert/dns"
	internalmcp "github.com/0xJacky/Nginx-UI/internal/mcp"
	acmestore "github.com/0xJacky/Nginx-UI/internal/modules/acme/store"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/gin-gonic/gin"
	"github.com/spf13/cast"
	"github.com/uozi-tech/cosy"
	cosyModel "github.com/uozi-tech/cosy/model"
	cosySettings "github.com/uozi-tech/cosy/settings"
)

type redactedDnsCredential struct {
	model.Model
	Name         string `json:"name"`
	Provider     string `json:"provider"`
	ProviderCode string `json:"provider_code"`
}

func redactDnsCredential(credential *model.DnsCredential) redactedDnsCredential {
	return redactedDnsCredential{
		Model:        credential.Model,
		Name:         credential.Name,
		Provider:     credential.Provider,
		ProviderCode: credential.ProviderCode,
	}
}

func GetDnsCredential(c *gin.Context) {
	id := cast.ToUint64(c.Param("id"))

	dnsCredential, err := acmestore.GetDnsCredential(c.Request.Context(), id)
	if isStorageUnavailable(err) {
		d := query.DnsCredential
		dnsCredential, err = d.FirstByID(id)
	}
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	if internalmcp.IsServiceTokenRequest(c) {
		c.JSON(http.StatusOK, redactDnsCredential(dnsCredential))
		return
	}
	type apiDnsCredential struct {
		model.Model
		Name         string `json:"name"`
		Provider     string `json:"provider"`
		ProviderCode string `json:"provider_code"`
		dns.Config
	}
	c.JSON(http.StatusOK, apiDnsCredential{
		Model:        dnsCredential.Model,
		Name:         dnsCredential.Name,
		Provider:     dnsCredential.Provider,
		ProviderCode: dnsCredential.ProviderCode,
		Config:       *dnsCredential.Config,
	})
}

func GetDnsCredentialList(c *gin.Context) {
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
	credentials, total, err := acmestore.ListDnsCredentials(c.Request.Context(), page, pageSize, acmestore.DnsCredentialFilters{
		NameLike: c.Query("name"), Provider: c.Query("provider"), ProviderCode: c.Query("provider_code"),
	})
	if isStorageUnavailable(err) {
		core := cosy.Core[model.DnsCredential](c).
			SetEqual("provider_code").
			SetEqual("provider").
			SetFussy("name")
		if internalmcp.IsServiceTokenRequest(c) {
			core.SetTransformer(redactDnsCredential)
		}
		core.PagingList()
		return
	}
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	var data any = credentials
	if internalmcp.IsServiceTokenRequest(c) {
		redacted := make([]redactedDnsCredential, 0, len(credentials))
		for index := range credentials {
			redacted = append(redacted, redactDnsCredential(&credentials[index]))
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

type DnsCredentialManageJson struct {
	Name         string `json:"name" binding:"required"`
	Provider     string `json:"provider"`
	ProviderCode string `json:"provider_code"`
	dns.Config
}

func AddDnsCredential(c *gin.Context) {
	var json DnsCredentialManageJson
	if !cosy.BindAndValid(c, &json) {
		return
	}

	providerCode := resolveProviderCode(json)
	json.Config.Code = providerCode
	json.Config.Name = json.Provider
	dnsCredential := model.DnsCredential{
		Name:         json.Name,
		Config:       &json.Config,
		Provider:     json.Provider,
		ProviderCode: providerCode,
	}

	d := query.DnsCredential

	err := d.Create(&dnsCredential)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}

	c.JSON(http.StatusOK, dnsCredential)
}

func EditDnsCredential(c *gin.Context) {
	id := cast.ToUint64(c.Param("id"))

	var json DnsCredentialManageJson
	if !cosy.BindAndValid(c, &json) {
		return
	}

	d := query.DnsCredential

	dnsCredential, err := d.FirstByID(id)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}

	json.Config.Name = json.Provider
	json.Config.Code = resolveProviderCode(json)
	_, err = d.Where(d.ID.Eq(dnsCredential.ID)).Updates(&model.DnsCredential{
		Name:         json.Name,
		Config:       &json.Config,
		Provider:     json.Provider,
		ProviderCode: resolveProviderCode(json),
	})

	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}

	GetDnsCredential(c)
}

func DeleteDnsCredential(c *gin.Context) {
	cosy.Core[model.DnsCredential](c).Destroy()
}

func resolveProviderCode(payload DnsCredentialManageJson) string {
	if trimmed := normalizeProviderCode(payload.ProviderCode); trimmed != "" {
		return trimmed
	}
	if trimmed := normalizeProviderCode(payload.Code); trimmed != "" {
		return trimmed
	}
	return normalizeProviderCode(payload.Provider)
}

func normalizeProviderCode(value string) string {
	return strings.TrimSpace(strings.ToLower(value))
}
