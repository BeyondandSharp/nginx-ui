package mcp

import (
	"github.com/0xJacky/Nginx-UI/internal/modules/ai/mcp/config"
	"github.com/0xJacky/Nginx-UI/internal/modules/ai/mcp/nginx"
)

func init() {
	config.Init()
	nginx.Init()
}
