// Package builtinmodules is the canonical list of modules compiled into a full
// core. They are not shipped as artifacts: the host registers them from this
// list, and the router mounts their HTTP routes at startup. A headless core
// does not link this package, so its binary stays small.
package builtinmodules

import (
	"slices"

	"github.com/0xJacky/Nginx-UI/internal/coremodules"
	"github.com/0xJacky/Nginx-UI/internal/modules/logmanagement"
	settingsmodule "github.com/0xJacky/Nginx-UI/internal/modules/settings"
	"github.com/0xJacky/Nginx-UI/internal/modules/sharedhelpers"
	"github.com/0xJacky/Nginx-UI/internal/modules/usersbase"
)

// modules is built once so the host and the router share the same module
// instances.
var modules = []coremodules.Builtin{
	settingsmodule.New(),
	usersbase.New(),
	logmanagement.New(),
}

// All returns every module compiled into the core, including the shared
// helper libraries, which exist so the module manager can list and toggle them.
func All() []coremodules.Builtin {
	return append(slices.Clone(modules), sharedhelpers.All()...)
}
