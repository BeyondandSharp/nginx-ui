package hostmode

import (
	"github.com/gin-gonic/gin"
)

// HostSetupTwoFactorMessage is the refusal an unverified caller sees on a host
// setup mutation. The core route table uses it with the same
// RequireVerifiedTwoFactorOrProxy gate the builtin registration applied.
const HostSetupTwoFactorMessage = "Two-factor authentication is required to change the host SSH setup"

// InitArtifactRouter mounts the host setup surface on a group whose base path
// is host/setup. The core route table in router/routers.go applies the caller
// gates (RejectInDemo, RequireSecureSession, RequireVerifiedTwoFactorOrProxy)
// and the runtime-node selection before dispatching here, and the artifact
// engine mounts the same handler list under /api so an artifact request can
// only ever reach this surface.
//
// The router deliberately does not mount the gates itself: the in-core
// registration and the artifact route table must stay one definition, and the
// gates have to run in the core process where the authenticated caller
// lives.
func InitArtifactRouter(r *gin.RouterGroup) {
	// Read-only rendering of the snippets for the parameters the operator
	// typed; nothing is stored and no connection is opened.
	r.GET("preview", Preview)
	r.POST("preview", Preview)
	// GetPublicKey only reads the default or configured key without a
	// verified session; any other path is gated inside the handler.
	r.GET("publickey", GetPublicKey)

	// Everything that writes SSH material into the container or opens an
	// outbound connection from it needs the same verified two-factor session
	// as POST settings/nginx/control, which is where the result ends up.
	r.POST("keypair", GenerateKeypair)
	r.DELETE("keypair", DeleteKeypair)
	r.GET("ssh-targets", SSHTargets)
	r.POST("connection", TestConnection)
	r.POST("discover", Discover)
	r.POST("diagnose", Diagnose)
	r.POST("verify", Verify)
	r.POST("host-key/scan", ScanHostKey)
	r.POST("host-key/trust", TrustScannedHostKey)
	r.POST("host-key/replace", ReplaceHostKey)
	r.DELETE("host-key", DeleteHostKey)
}
