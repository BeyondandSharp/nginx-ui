// Package builtinmodules is the canonical list of modules compiled into a full
// core. They are not shipped as artifacts: the host registers them from this
// list, and the router mounts their HTTP routes at startup. A headless core
// does not link this package, so its binary stays small.
package builtinmodules

import (
	"slices"

	"github.com/0xJacky/Nginx-UI/internal/coremodules"
	"github.com/0xJacky/Nginx-UI/internal/modules/acme"
	aimodule "github.com/0xJacky/Nginx-UI/internal/modules/ai"
	auditmodule "github.com/0xJacky/Nginx-UI/internal/modules/audit"
	backupmodule "github.com/0xJacky/Nginx-UI/internal/modules/backup"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore"
	dnsmodule "github.com/0xJacky/Nginx-UI/internal/modules/dns"
	geoip "github.com/0xJacky/Nginx-UI/internal/modules/geoip"
	hostmode "github.com/0xJacky/Nginx-UI/internal/modules/hostmode"
	licensemodule "github.com/0xJacky/Nginx-UI/internal/modules/license"
	logcollect "github.com/0xJacky/Nginx-UI/internal/modules/logcollect"
	"github.com/0xJacky/Nginx-UI/internal/modules/logmanagement"
	logstore "github.com/0xJacky/Nginx-UI/internal/modules/logstore"
	"github.com/0xJacky/Nginx-UI/internal/modules/metricsdisplay"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement"
	nodesmodule "github.com/0xJacky/Nginx-UI/internal/modules/nodes"
	"github.com/0xJacky/Nginx-UI/internal/modules/notify"
	selfcheckmodule "github.com/0xJacky/Nginx-UI/internal/modules/selfcheck"
	settingsmodule "github.com/0xJacky/Nginx-UI/internal/modules/settings"
	terminalmodule "github.com/0xJacky/Nginx-UI/internal/modules/terminal"
	upgrademodule "github.com/0xJacky/Nginx-UI/internal/modules/upgrade"
	"github.com/0xJacky/Nginx-UI/internal/modules/usersbase"
	"github.com/0xJacky/Nginx-UI/internal/modules/usersext"
)

// modules is built once so the host and the router share the same module
// instances.
var modules = []coremodules.Builtin{
	settingsmodule.New(),
	usersbase.New(),
	usersext.New(),
	nginxmanagement.New(),
	metricsdisplay.New(),
	logmanagement.New(),
	logstore.New(),
	logcollect.New(),
	certstore.New(),
	acme.New(),
	notify.New(),
	licensemodule.New(),
	geoip.New(),
	upgrademodule.New(),
	backupmodule.New(),
	aimodule.New(),
	hostmode.New(),
	nodesmodule.New(),
	dnsmodule.New(),
	auditmodule.New(),
	terminalmodule.New(),
	selfcheckmodule.New(),
}

// All returns every module compiled into the core.
func All() []coremodules.Builtin {
	return slices.Clone(modules)
}
