package agentnode

import (
	"net/http"

	"github.com/0xJacky/Nginx-UI/api/template"
	"github.com/0xJacky/Nginx-UI/internal/agentnode"
)

// registerTemplateRoutes registers the template rendering endpoints the
// controller answers itself for a standalone agent node. Content generation is
// entirely local; these handlers reuse api/template unchanged, so the rendered
// template is identical to the one the local instance produces.
func registerTemplateRoutes() {
	agentnode.Register(http.MethodGet, "/api/default_site_template", agentnode.UICapSites,
		template.GetDefaultSiteTemplate)
	agentnode.Register(http.MethodGet, "/api/templates/configs", agentnode.UICapSites,
		template.GetTemplateConfList)
	agentnode.Register(http.MethodGet, "/api/templates/blocks", agentnode.UICapSites,
		template.GetTemplateBlockList)
	agentnode.Register(http.MethodGet, "/api/templates/block/:name", agentnode.UICapSites,
		template.GetTemplateBlock)
	agentnode.Register(http.MethodPost, "/api/templates/block/:name", agentnode.UICapSites,
		template.GetTemplateBlock)
	agentnode.Register(http.MethodPost, "/api/templates/quick_config", agentnode.UICapSites,
		template.GetQuickConfig)
	agentnode.Register(http.MethodPost, "/api/templates/quick_config/analyze", agentnode.UICapSites,
		template.AnalyzeQuickConfig)
}
