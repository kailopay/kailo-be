package stellar

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/stellar/go-stellar-sdk/keypair"
)

// Signer is the signing port used by the settlement client. LocalSigner wraps
// a Stellar secret in process; ExternalHTTPSSigner delegates to a KMS/HSM or
// remote multi-signature service without ever loading the key into this
// process. The client only ever exchanges a transaction hash and its signature.
type Signer interface {
	Address() string
	SignHash(ctx context.Context, hash []byte) (signatureBase64 string, err error)
}

type localSigner struct {
	key *keypair.Full
}

// NewLocalSigner parses an in-process Stellar secret.
func NewLocalSigner(secret string) (Signer, error) {
	key, err := keypair.ParseFull(strings.TrimSpace(secret))
	if err != nil {
		return nil, errors.New("invalid Stellar signing secret")
	}
	return &localSigner{key: key}, nil
}

func (s *localSigner) Address() string { return s.key.Address() }

func (s *localSigner) SignHash(_ context.Context, hash []byte) (string, error) {
	if len(hash) != 32 {
		return "", errors.New("Stellar signer requires a 32-byte transaction hash")
	}
	return s.key.SignBase64(hash)
}

// ExternalHTTPSignerConfig configures the remote signer seam. The service must
// accept {"hash":"<base64>"} and return {"signature":"<base64>"}.
type ExternalHTTPSignerConfig struct {
	URL        string
	Token      string
	PublicKey  string
	HTTPClient *http.Client
	Timeout    time.Duration
}

type externalHTTPSSigner struct {
	url       string
	token     string
	publicKey string
	client    *http.Client
	timeout   time.Duration
}

func NewExternalHTTPSSigner(config ExternalHTTPSignerConfig) (Signer, error) {
	if !strings.HasPrefix(config.URL, "https://") || strings.TrimSpace(config.PublicKey) == "" ||
		strings.TrimSpace(config.Token) == "" || config.HTTPClient == nil || config.Timeout <= 0 {
		return nil, errors.New("valid external Stellar signer configuration is required")
	}
	return &externalHTTPSSigner{url: config.URL, token: config.Token, publicKey: strings.TrimSpace(config.PublicKey),
		client: config.HTTPClient, timeout: config.Timeout}, nil
}

func (s *externalHTTPSSigner) Address() string { return s.publicKey }

func (s *externalHTTPSSigner) SignHash(ctx context.Context, hash []byte) (string, error) {
	if len(hash) != 32 {
		return "", errors.New("Stellar signer requires a 32-byte transaction hash")
	}
	body, err := json.Marshal(map[string]string{"hash": base64.StdEncoding.EncodeToString(hash)})
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+s.token)
	response, err := s.client.Do(request)
	if err != nil {
		return "", fmt.Errorf("calling external Stellar signer: %w", err)
	}
	defer response.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(response.Body, 64<<10))
	if err != nil || response.StatusCode != http.StatusOK {
		return "", errors.New("external Stellar signer rejected the request")
	}
	var result struct {
		Signature string `json:"signature"`
	}
	if err := json.Unmarshal(payload, &result); err != nil || result.Signature == "" {
		return "", errors.New("invalid external Stellar signer response")
	}
	return result.Signature, nil
}
