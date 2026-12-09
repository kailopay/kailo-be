package usecase

import (
	"crypto/sha256"
	"io"

	"golang.org/x/crypto/hkdf"
)

// DeriveSubkey derives a purpose-scoped key from a configured root secret.
// The versioned salt and info values keep the resulting keys independent even
// when operators reuse one root across several features, and allow a new
// version to be introduced without changing the root.
func DeriveSubkey(root []byte, purpose string) []byte {
	if len(root) == 0 || purpose == "" {
		return nil
	}
	reader := hkdf.New(sha256.New, root, []byte("kailopay/subkeys/salt/v1"), []byte("kailopay/"+purpose))
	key := make([]byte, 32)
	if _, err := io.ReadFull(reader, key); err != nil {
		return nil
	}
	return key
}

const (
	SubkeyOAuthTransaction = "oauth-transaction/v1"
	SubkeyEmailPayload     = "email-payload/v1"
	SubkeySessionToken     = "session-token/v1"
	SubkeyAPIKeyPepper     = "api-key-pepper/v1"
	SubkeyWebhookSecret    = "webhook-secret/v1"
)
