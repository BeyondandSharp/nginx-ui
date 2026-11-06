package nodeauth

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nodeauth/signing"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/stretchr/testify/require"
)

type compatStore struct {
	credential *signing.Credential
}

func (s *compatStore) LookupControllerCredential(context.Context, string) (*signing.Credential, error) {
	return s.credential, nil
}

func (s *compatStore) TouchControllerCredential(context.Context, string, time.Time) error {
	return nil
}

func newCompatRequest(t *testing.T, body string) *http.Request {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost,
		"https://node.example/api/configs?sort=name",
		io.NopCloser(strings.NewReader(body)))
	require.NoError(t, err)
	return request
}

// TestAgentSigningPackageAcceptsControllerRequests proves the wire format the
// minimal agent verifies is the same one the controller produces. The two
// implementations are kept separate so the agent does not import the model,
// database, or controller settings; this test is the contract between them.
func TestAgentSigningPackageAcceptsControllerRequests(t *testing.T) {
	_, privateKey, now := setupSignatureTest(t)
	verifier := &signing.Verifier{
		InstanceID: settings.NodeSettings.InstanceID,
		Store: &compatStore{credential: &signing.Credential{
			CredentialID:         "22222222-2222-4222-8222-222222222222",
			ControllerInstanceID: "33333333-3333-4333-8333-333333333333",
			PublicKey:            privateKey.Public().(ed25519.PublicKey),
		}},
	}

	request := newSignedTestRequest(t, privateKey, now)
	principal, err := verifier.VerifyRequestAt(request, now)
	require.NoError(t, err)
	require.Equal(t, "22222222-2222-4222-8222-222222222222", principal.CredentialID)
	require.Equal(t, signing.AuthMethodPaired, principal.AuthMethod)
	signing.CloseStagedBody(request)
}

// TestControllerAcceptsAgentSignedRequests is the opposite direction: an agent
// that signs a request with the shared signing package must pass the
// controller's original verifier.
func TestControllerAcceptsAgentSignedRequests(t *testing.T) {
	database, privateKey, now := setupSignatureTest(t)
	request := newCompatRequest(t, `{"name":"example"}`)
	require.NoError(t, signing.SignRequestWithKey(
		request,
		"22222222-2222-4222-8222-222222222222",
		settings.NodeSettings.InstanceID,
		privateKey,
		now,
	))
	t.Cleanup(func() { signing.CloseStagedBody(request) })

	principal, err := verifyRequest(request, database, now, NewReplayCache(100))
	require.NoError(t, err)
	require.Equal(t, "22222222-2222-4222-8222-222222222222", principal.CredentialID)
	require.Equal(t, model.NodeAuthMethodPaired, principal.AuthMethod)
}

func TestAgentSigningPackageAcceptsSharedSecretRequests(t *testing.T) {
	originalSecret := settings.NodeSettings.Secret
	t.Cleanup(func() { settings.NodeSettings.Secret = originalSecret })
	settings.NodeSettings.Secret = "compat-shared-secret"

	verifier := &signing.Verifier{
		InstanceID:   settings.NodeSettings.InstanceID,
		SharedSecret: settings.NodeSettings.Secret,
		Store:        &compatStore{},
	}
	now := time.Unix(2_000_000_000, 0)
	request := newCompatRequest(t, `{"name":"example"}`)
	require.NoError(t, SignRequestWithSharedSecret(request, []byte(settings.NodeSettings.Secret), now))

	principal, err := verifier.VerifyRequestAt(request, now)
	require.NoError(t, err)
	require.Equal(t, signing.AuthMethodLegacy, principal.AuthMethod)
	signing.CloseStagedBody(request)
}

func TestAgentSigningAuthMethodConstantsMatchModel(t *testing.T) {
	require.Equal(t, model.NodeAuthMethodLegacy, signing.AuthMethodLegacy)
	require.Equal(t, model.NodeAuthMethodPaired, signing.AuthMethodPaired)
}

func TestAgentSigningUpgradeConfirmationMatchesController(t *testing.T) {
	secret := []byte("compat-shared-secret")
	publicKey, _, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	const controllerID = "11111111-1111-4111-8111-111111111111"
	const credentialID = "22222222-2222-4222-8222-222222222222"
	const targetID = "33333333-3333-4333-8333-333333333333"

	agentConfirmation, err := signing.SignUpgradeConfirmation(secret, controllerID, publicKey, credentialID, targetID)
	require.NoError(t, err)
	require.NoError(t, VerifyUpgradeConfirmation(secret, controllerID, publicKey, credentialID, targetID, agentConfirmation))

	controllerConfirmation, err := SignUpgradeConfirmation(secret, controllerID, publicKey, credentialID, targetID)
	require.NoError(t, err)
	require.NoError(t, signing.VerifyUpgradeConfirmation(secret, controllerID, publicKey, credentialID, targetID, controllerConfirmation))
}
