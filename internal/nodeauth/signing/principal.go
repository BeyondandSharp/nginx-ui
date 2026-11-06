package signing

// Authentication methods reported by a verified request. The values match the
// controller's model.NodeAuthMethod* constants; they are duplicated here so
// the agent does not import the model package (and through it, lego and GORM).
const (
	AuthMethodLegacy = "legacy_secret"
	AuthMethodPaired = "paired_ed25519"
)

// Principal is the verified identity of the controller that sent a request.
type Principal struct {
	CredentialID         string
	ControllerInstanceID string
	AuthMethod           string
}
