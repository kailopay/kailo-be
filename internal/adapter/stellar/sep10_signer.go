package stellar

import (
	"context"
	cryptorand "crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/febry3/kailopay-be/internal/usecase"
	"github.com/stellar/go-stellar-sdk/keypair"
	"github.com/stellar/go-stellar-sdk/txnbuild"
	"github.com/stellar/go-stellar-sdk/xdr"
)

const (
	sep10MediumThreshold txnbuild.Threshold = 2
	sep10ResponseLimit                      = 1 << 20
)

type SEP10SignerConfig struct {
	ServerSecret  string
	Network       string
	WebAuthDomain string
	HomeDomain    string
	Timebound     time.Duration
	// AccountLoader resolves the on-chain signer set and thresholds for the
	// authenticated account. When nil, verification falls back to the account
	// master key, which is only safe for accounts that do not exist yet.
	AccountLoader SEP10AccountLoader
	// ClientDomains resolves the SIGNING_KEY for an optional SEP-10
	// client_domain. When nil, client_domain challenges are rejected.
	ClientDomains SEP10ClientDomainKeyResolver
}

// SEP10ClientDomainKeyResolver returns the wallet's SIGNING_KEY from its
// https://<domain>/.well-known/stellar.toml.
type SEP10ClientDomainKeyResolver interface {
	SigningKey(ctx context.Context, domain string) (string, error)
}

// SEP10AccountLoader reads the signer set and medium threshold for an account.
// exists is false when the account has not been funded yet; the master key is
// then the only possible signer.
type SEP10AccountLoader interface {
	LoadSigners(ctx context.Context, accountID string) (signers map[string]int32, mediumThreshold uint8, exists bool, err error)
}

type SEP10Signer struct {
	config        SEP10SignerConfig
	server        *keypair.Full
	serverAccount string
}

func NewSEP10Signer(config SEP10SignerConfig) (*SEP10Signer, error) {
	if strings.TrimSpace(config.ServerSecret) == "" || strings.TrimSpace(config.Network) == "" ||
		strings.TrimSpace(config.WebAuthDomain) == "" || strings.TrimSpace(config.HomeDomain) == "" || config.Timebound <= 0 {
		return nil, errors.New("valid SEP-10 signer configuration is required")
	}
	parsed, err := keypair.Parse(config.ServerSecret)
	if err != nil {
		return nil, fmt.Errorf("parsing SEP-10 server secret: %w", err)
	}
	server, ok := parsed.(*keypair.Full)
	if !ok {
		return nil, errors.New("SEP-10 server secret must be a signing key")
	}
	return &SEP10Signer{config: config, server: server, serverAccount: server.Address()}, nil
}

func (s *SEP10Signer) ServerAccount() string { return s.serverAccount }

func (s *SEP10Signer) ValidateAccount(account string) error {
	account = strings.TrimSpace(account)
	if account == "" {
		return errors.New("SEP-10 requires a Stellar account")
	}
	if strings.HasPrefix(account, "G") {
		if _, err := keypair.ParseAddress(account); err != nil {
			return fmt.Errorf("invalid Stellar account: %w", err)
		}
		return nil
	}
	if strings.HasPrefix(account, "M") {
		if _, err := xdr.AddressToMuxedAccount(account); err != nil {
			return fmt.Errorf("invalid Stellar muxed account: %w", err)
		}
		return nil
	}
	return errors.New("SEP-10 requires a classic or muxed Stellar account")
}

func (s *SEP10Signer) BuildChallenge(account, memo, clientDomain string) (string, []byte, error) {
	if err := s.ValidateAccount(account); err != nil {
		return "", nil, err
	}
	clientDomain = strings.TrimSpace(clientDomain)
	if clientDomain != "" {
		normalized, err := NormalizeSEP10ClientDomain(clientDomain)
		if err != nil {
			return "", nil, err
		}
		if s.config.ClientDomains == nil {
			return "", nil, errors.New("SEP-10 client_domain is not enabled")
		}
		clientDomain = normalized
	}
	var memoID *txnbuild.MemoID
	if strings.TrimSpace(memo) != "" {
		parsed, err := strconv.ParseUint(strings.TrimSpace(memo), 10, 64)
		if err != nil {
			return "", nil, errors.New("SEP-10 memo must be an unsigned 64-bit integer")
		}
		value := txnbuild.MemoID(parsed)
		memoID = &value
	}
	var (
		transaction *txnbuild.Transaction
		err         error
	)
	if clientDomain != "" {
		transaction, err = s.buildChallengeWithClientDomain(account, memoID, clientDomain)
		if err != nil {
			return "", nil, err
		}
	} else {
		transaction, err = txnbuild.BuildChallengeTx(
			s.server.Seed(), account, s.config.WebAuthDomain, s.config.HomeDomain,
			s.config.Network, s.config.Timebound, memoID,
		)
		if err != nil {
			return "", nil, fmt.Errorf("building SEP-10 challenge transaction: %w", err)
		}
	}
	hash, err := sep10ChallengeHash(transaction, s.config.Network)
	if err != nil {
		return "", nil, fmt.Errorf("hashing SEP-10 challenge transaction: %w", err)
	}
	encoded, err := transaction.Base64()
	if err != nil {
		return "", nil, fmt.Errorf("encoding SEP-10 challenge transaction: %w", err)
	}
	return encoded, append([]byte(nil), hash[:]...), nil
}

// buildChallengeWithClientDomain mirrors txnbuild.BuildChallengeTx and appends
// the client_domain manage_data operation. The upstream helper has no hook for
// extra operations, so the envelope is assembled directly.
func (s *SEP10Signer) buildChallengeWithClientDomain(account string, memo *txnbuild.MemoID, clientDomain string) (*txnbuild.Transaction, error) {
	randomNonce := make([]byte, 48)
	if _, err := cryptorand.Read(randomNonce); err != nil {
		return nil, errors.New("generating SEP-10 challenge nonce")
	}
	clientNonce := make([]byte, 48)
	if _, err := cryptorand.Read(clientNonce); err != nil {
		return nil, errors.New("generating SEP-10 client domain nonce")
	}
	now := time.Now().UTC()
	params := txnbuild.TransactionParams{
		SourceAccount:        &txnbuild.SimpleAccount{AccountID: s.serverAccount, Sequence: 0},
		IncrementSequenceNum: false,
		Operations: []txnbuild.Operation{
			&txnbuild.ManageData{
				SourceAccount: account,
				Name:          s.config.HomeDomain + " auth",
				Value:         []byte(base64.StdEncoding.EncodeToString(randomNonce)),
			},
			&txnbuild.ManageData{
				SourceAccount: s.serverAccount,
				Name:          "web_auth_domain",
				Value:         []byte(s.config.WebAuthDomain),
			},
			&txnbuild.ManageData{
				SourceAccount: s.serverAccount,
				Name:          clientDomain + " auth",
				Value:         []byte(base64.StdEncoding.EncodeToString(clientNonce)),
			},
		},
		BaseFee: txnbuild.MinBaseFee,
		Preconditions: txnbuild.Preconditions{
			TimeBounds: txnbuild.NewTimebounds(now.Unix(), now.Add(s.config.Timebound).Unix()),
		},
	}
	if memo != nil {
		params.Memo = memo
	}
	transaction, err := txnbuild.NewTransaction(params)
	if err != nil {
		return nil, fmt.Errorf("building SEP-10 client domain challenge: %w", err)
	}
	transaction, err = transaction.Sign(s.config.Network, s.server)
	if err != nil {
		return nil, fmt.Errorf("signing SEP-10 client domain challenge: %w", err)
	}
	return transaction, nil
}

func (s *SEP10Signer) VerifyChallenge(ctx context.Context, challenge string) (string, string, string, []byte, error) {
	transaction, account, matchedHomeDomain, memo, err := txnbuild.ReadChallengeTx(
		challenge, s.serverAccount, s.config.Network, s.config.WebAuthDomain, []string{s.config.HomeDomain},
	)
	if err != nil {
		return "", "", "", nil, fmt.Errorf("reading SEP-10 challenge transaction: %w", err)
	}
	if matchedHomeDomain != s.config.HomeDomain {
		return "", "", "", nil, errors.New("SEP-10 home domain mismatch")
	}
	if err := s.ValidateAccount(account); err != nil {
		return "", "", "", nil, err
	}
	clientDomain, err := s.clientDomainOperation(transaction)
	if err != nil {
		return "", "", "", nil, err
	}
	baseAccount, err := sep10ClassicAccount(account)
	if err != nil {
		return "", "", "", nil, err
	}
	signers, threshold, err := s.requiredSigners(ctx, baseAccount)
	if err != nil {
		return "", "", "", nil, err
	}
	var clientSigningKey string
	if clientDomain != "" {
		if s.config.ClientDomains == nil {
			return "", "", "", nil, errors.New("SEP-10 client_domain is not enabled")
		}
		clientSigningKey, err = s.config.ClientDomains.SigningKey(ctx, clientDomain)
		if err != nil {
			return "", "", "", nil, fmt.Errorf("resolving SEP-10 client domain: %w", err)
		}
		// The client domain key must sign, but it must not contribute weight to
		// the wallet account threshold. Preserve an existing wallet weight if
		// the same key is also an account signer.
		if _, existing := signers[clientSigningKey]; !existing {
			signers[clientSigningKey] = 0
		}
	}
	signersFound, err := txnbuild.VerifyChallengeTxThreshold(
		challenge, s.serverAccount, s.config.Network, s.config.WebAuthDomain,
		[]string{s.config.HomeDomain}, threshold, signers,
	)
	if err != nil {
		return "", "", "", nil, fmt.Errorf("verifying SEP-10 wallet signature: %w", err)
	}
	if clientSigningKey != "" && !containsString(signersFound, clientSigningKey) {
		return "", "", "", nil, errors.New("SEP-10 client domain signature is missing")
	}
	memoValue := ""
	if memo != nil {
		memoValue = strconv.FormatUint(uint64(*memo), 10)
	}
	hash, err := sep10ChallengeHash(transaction, s.config.Network)
	if err != nil {
		return "", "", "", nil, fmt.Errorf("hashing signed SEP-10 challenge: %w", err)
	}
	return account, memoValue, clientDomain, append([]byte(nil), hash[:]...), nil
}

// clientDomainOperation finds the SEP-10 client_domain marker: a server-sourced
// manage_data operation named "<domain> auth" with a 48-byte base64 nonce.
func (s *SEP10Signer) clientDomainOperation(transaction *txnbuild.Transaction) (string, error) {
	for _, operation := range transaction.Operations() {
		data, ok := operation.(*txnbuild.ManageData)
		if !ok || data.SourceAccount != s.serverAccount {
			continue
		}
		name := strings.TrimSuffix(data.Name, " auth")
		if name == data.Name || name == s.config.HomeDomain || name == "" {
			continue
		}
		domain, err := NormalizeSEP10ClientDomain(name)
		if err != nil {
			return "", fmt.Errorf("invalid SEP-10 client domain operation: %w", err)
		}
		nonce, err := base64.StdEncoding.DecodeString(string(data.Value))
		if err != nil || len(nonce) != 48 {
			return "", errors.New("invalid SEP-10 client domain nonce")
		}
		return domain, nil
	}
	return "", nil
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

// requiredSigners builds the signer summary used for threshold verification.
// The server account is never part of the client signer summary, so a server
// signature cannot contribute client weight.
func (s *SEP10Signer) requiredSigners(ctx context.Context, account string) (txnbuild.SignerSummary, txnbuild.Threshold, error) {
	summary := txnbuild.SignerSummary{}
	if s.config.AccountLoader == nil {
		// Local/test mode without Horizon: only an unfunded account can be
		// authenticated this way, so the master key is the sole signer.
		summary[account] = 1
		return summary, 1, nil
	}
	signers, mediumThreshold, exists, err := s.config.AccountLoader.LoadSigners(ctx, account)
	if err != nil {
		return nil, 0, fmt.Errorf("loading SEP-10 account signers: %w", err)
	}
	if !exists {
		// Master-key fallback is restricted to accounts that do not exist.
		summary[account] = 1
		return summary, 1, nil
	}
	for signer, weight := range signers {
		if signer == s.serverAccount || weight <= 0 || !strings.HasPrefix(signer, "G") {
			continue
		}
		summary[signer] = weight
	}
	if len(summary) == 0 {
		return nil, 0, errors.New("SEP-10 account has no usable signers")
	}
	threshold := sep10MediumThreshold
	if mediumThreshold > 0 {
		threshold = txnbuild.Threshold(mediumThreshold)
	}
	return summary, threshold, nil
}

func sep10ClassicAccount(account string) (string, error) {
	if !strings.HasPrefix(account, "M") {
		return account, nil
	}
	muxed, err := xdr.AddressToMuxedAccount(account)
	if err != nil {
		return "", fmt.Errorf("parsing SEP-10 muxed account: %w", err)
	}
	classicID := muxed.ToAccountId()
	classic, err := classicID.GetAddress()
	if err != nil {
		return "", fmt.Errorf("deriving SEP-10 classic account: %w", err)
	}
	return classic, nil
}

func sep10ChallengeHash(transaction *txnbuild.Transaction, network string) ([32]byte, error) {
	unsigned, err := transaction.ClearSignatures()
	if err != nil {
		return [32]byte{}, fmt.Errorf("clearing SEP-10 challenge signatures: %w", err)
	}
	return unsigned.Hash(network)
}

// HorizonSEP10AccountLoader resolves signer weights and thresholds from
// Horizon's account endpoint.
type HorizonSEP10AccountLoader struct {
	endpoint   *url.URL
	httpClient *http.Client
}

func NewHorizonSEP10AccountLoader(horizonURL string, httpClient *http.Client) (*HorizonSEP10AccountLoader, error) {
	endpoint, err := url.Parse(strings.TrimRight(horizonURL, "/"))
	if err != nil || !endpoint.IsAbs() || httpClient == nil {
		return nil, errors.New("valid Horizon URL and HTTP client are required")
	}
	return &HorizonSEP10AccountLoader{endpoint: endpoint, httpClient: httpClient}, nil
}

func (l *HorizonSEP10AccountLoader) LoadSigners(ctx context.Context, accountID string) (map[string]int32, uint8, bool, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, l.endpoint.String()+"/accounts/"+url.PathEscape(accountID), nil)
	if err != nil {
		return nil, 0, false, fmt.Errorf("creating Horizon account request: %w", err)
	}
	request.Header.Set("Accept", "application/json")
	response, err := l.httpClient.Do(request)
	if err != nil {
		return nil, 0, false, fmt.Errorf("requesting Horizon account: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotFound {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, sep10ResponseLimit))
		return nil, 0, false, nil
	}
	if response.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, sep10ResponseLimit))
		return nil, 0, false, fmt.Errorf("Horizon account request failed with status %d", response.StatusCode)
	}
	var payload struct {
		Thresholds struct {
			MediumThreshold int32 `json:"med_threshold"`
		} `json:"thresholds"`
		Signers []struct {
			Key    string `json:"key"`
			Weight int32  `json:"weight"`
		} `json:"signers"`
	}
	decoder := json.NewDecoder(io.LimitReader(response.Body, sep10ResponseLimit))
	if err := decoder.Decode(&payload); err != nil {
		return nil, 0, false, fmt.Errorf("decoding Horizon account: %w", err)
	}
	signers := make(map[string]int32, len(payload.Signers))
	for _, signer := range payload.Signers {
		if !strings.HasPrefix(signer.Key, "G") {
			continue
		}
		signers[signer.Key] = signer.Weight
	}
	threshold := payload.Thresholds.MediumThreshold
	if threshold < 0 || threshold > 255 {
		return nil, 0, false, errors.New("Horizon account threshold is out of range")
	}
	return signers, uint8(threshold), true, nil
}

// ValidateAccountPolicy verifies that an operational account has at least the
// configured number of weighted signers and medium threshold. It is used at
// worker startup when the deployment requires multi-signature custody.
func ValidateAccountPolicy(ctx context.Context, loader SEP10AccountLoader, account string, minSigners int, minThreshold uint8) error {
	if loader == nil || minSigners <= 0 || minThreshold == 0 {
		return errors.New("valid account policy requirements are required")
	}
	signers, threshold, exists, err := loader.LoadSigners(ctx, account)
	if err != nil {
		return fmt.Errorf("loading account signers: %w", err)
	}
	if !exists {
		return fmt.Errorf("operational account %s does not exist", account)
	}
	weighted := 0
	for signer, weight := range signers {
		if strings.HasPrefix(signer, "G") && weight > 0 {
			weighted++
		}
	}
	if weighted < minSigners {
		return fmt.Errorf("account %s has %d weighted signers, need at least %d", account, weighted, minSigners)
	}
	if threshold < minThreshold {
		return fmt.Errorf("account %s medium threshold %d is below %d", account, threshold, minThreshold)
	}
	return nil
}

var (
	_ usecase.SEP10Signer          = (*SEP10Signer)(nil)
	_ SEP10ClientDomainKeyResolver = (*SEP10ClientDomainResolver)(nil)
	_ SEP10AccountLoader           = (*HorizonSEP10AccountLoader)(nil)
)
