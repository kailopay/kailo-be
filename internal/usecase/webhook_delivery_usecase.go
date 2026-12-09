package usecase

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"

	"golang.org/x/crypto/hkdf"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	WebhookDeliveryDelivered            = "delivered"
	WebhookDeliveryRetryScheduled       = "retry_scheduled"
	WebhookDeliveryFailed               = "failed"
	WebhookDeliveryExhausted            = "exhausted"
	webhookResponseBodyLimit      int64 = 64 << 10
)

// WebhookDNSResolver is deliberately small so delivery policy can be tested
// without making network calls.
type WebhookDNSResolver interface {
	LookupIP(ctx context.Context, host string) ([]net.IP, error)
}

type systemWebhookDNSResolver struct{}

func (systemWebhookDNSResolver) LookupIP(ctx context.Context, host string) ([]net.IP, error) {
	return net.DefaultResolver.LookupIP(ctx, "ip", host)
}

func NewWebhookDNSResolver() WebhookDNSResolver { return systemWebhookDNSResolver{} }

// WebhookHTTPClient is the only network seam used by webhook delivery.
type WebhookHTTPClient interface {
	Do(request *http.Request) (*http.Response, error)
}

// WebhookSecretProtector protects endpoint signing secrets at rest. A hash is
// insufficient because the worker must recover the secret to sign a payload.
type WebhookSecretProtector interface {
	Protect(secret string) ([]byte, error)
	Unprotect(protected []byte) (string, error)
}

// WebhookSecretBox uses an authenticated encryption key supplied by the
// application secret configuration. The key is derived with HKDF and a
// versioned info value so it is distinct from other uses of the same root
// material, and the associated data binds a ciphertext to its purpose.
type WebhookSecretBox struct {
	aead     cipher.AEAD
	previous []cipher.AEAD
}

const webhookSecretAAD = "kailopay/webhook-secret/v1"

func NewWebhookSecretBox(key []byte) (*WebhookSecretBox, error) {
	return newWebhookSecretBox(key, nil)
}

// NewWebhookSecretBoxWithPrevious supports key rotation by accepting a
// previous root key for decryption while encrypting with the current one.
func NewWebhookSecretBoxWithPrevious(key, previous []byte) (*WebhookSecretBox, error) {
	return newWebhookSecretBox(key, previous)
}

func newWebhookSecretBox(key, previous []byte) (*WebhookSecretBox, error) {
	if len(key) < 32 {
		return nil, errors.New("webhook secret encryption key must be at least 32 bytes")
	}
	aead, err := webhookSecretAEAD(key)
	if err != nil {
		return nil, err
	}
	box := &WebhookSecretBox{aead: aead}
	if len(previous) >= 32 {
		if oldAEAD, oldErr := webhookSecretAEAD(previous); oldErr == nil {
			box.previous = append(box.previous, oldAEAD)
		}
	}
	return box, nil
}

func webhookSecretAEAD(key []byte) (cipher.AEAD, error) {
	derived := make([]byte, 32)
	reader := hkdf.New(sha256.New, key, []byte("kailopay/webhook-secret/salt/v1"), []byte(webhookSecretAAD))
	if _, err := io.ReadFull(reader, derived); err != nil {
		return nil, fmt.Errorf("deriving webhook secret key: %w", err)
	}
	block, err := aes.NewCipher(derived)
	if err != nil {
		return nil, fmt.Errorf("creating webhook secret cipher: %w", err)
	}
	return cipher.NewGCM(block)
}

func (b *WebhookSecretBox) Protect(secret string) ([]byte, error) {
	if b == nil || b.aead == nil || secret == "" {
		return nil, errors.New("webhook secret protector is not initialized")
	}
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, fmt.Errorf("generating webhook secret nonce: %w", err)
	}
	return b.aead.Seal(nonce, nonce, []byte(secret), []byte(webhookSecretAAD)), nil
}

func (b *WebhookSecretBox) Unprotect(protected []byte) (string, error) {
	if b == nil || b.aead == nil {
		return "", errors.New("webhook secret protector is not initialized")
	}
	nonceSize := b.aead.NonceSize()
	if len(protected) <= nonceSize {
		return "", errors.New("webhook secret reference is invalid")
	}
	if secret, err := b.aead.Open(nil, protected[:nonceSize], protected[nonceSize:], []byte(webhookSecretAAD)); err == nil {
		return string(secret), nil
	}
	// Legacy ciphertext (pre-AAD) or rotated key.
	if secret, err := b.aead.Open(nil, protected[:nonceSize], protected[nonceSize:], nil); err == nil {
		return string(secret), nil
	}
	for _, previous := range b.previous {
		if secret, err := previous.Open(nil, protected[:nonceSize], protected[nonceSize:], []byte(webhookSecretAAD)); err == nil {
			return string(secret), nil
		}
	}
	return "", errors.New("webhook secret reference cannot be opened")
}

// BuildWebhookSignature signs the exact bytes sent over the wire. Consumers
// verify using HMAC-SHA256 over "timestamp.eventID.payload" so the event
// identity, timestamp, and raw body are all authenticated.
func BuildWebhookSignature(eventID string, timestamp time.Time, payload, secret []byte) string {
	unix := timestamp.UTC().Unix()
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte(strconv.FormatInt(unix, 10) + "." + eventID + "."))
	_, _ = mac.Write(payload)
	return "v1=" + hex.EncodeToString(mac.Sum(nil))
}

// ResolveWebhookDestination resolves the host once and rejects every private,
// local, link-local, multicast, unspecified, reserved, mapped, or metadata
// address. All returned addresses are validated so callers can dial them
// without a second DNS lookup.
func ResolveWebhookDestination(ctx context.Context, rawURL string, resolver WebhookDNSResolver) ([]netip.Addr, string, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || parsed.Hostname() == "" {
		return nil, "", ErrInvalidWebhookURL
	}
	host := strings.TrimSuffix(strings.ToLower(parsed.Hostname()), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") ||
		host == "metadata.google.internal" || strings.HasSuffix(host, ".internal") {
		return nil, "", ErrInvalidWebhookURL
	}
	if resolver == nil {
		resolver = systemWebhookDNSResolver{}
	}
	var ips []net.IP
	if literal := net.ParseIP(host); literal != nil {
		ips = []net.IP{literal}
	} else {
		ips, err = resolver.LookupIP(ctx, host)
		if err != nil {
			return nil, "", fmt.Errorf("resolving webhook destination: %w", err)
		}
	}
	if len(ips) == 0 {
		return nil, "", ErrInvalidWebhookURL
	}
	out := make([]netip.Addr, 0, len(ips))
	for _, ip := range ips {
		addr, ok := netipAddr(ip)
		if !ok || isBlockedWebhookAddr(addr) {
			return nil, "", ErrInvalidWebhookURL
		}
		out = append(out, addr)
	}
	return out, host, nil
}

// ValidateWebhookDestination resolves the host at delivery time and rejects
// every private, local, link-local, multicast, unspecified, or reserved
// address. All resolved answers must be public so a mixed DNS response cannot
// smuggle a private destination through the policy.
func ValidateWebhookDestination(ctx context.Context, rawURL string, resolver WebhookDNSResolver) error {
	_, _, err := ResolveWebhookDestination(ctx, rawURL, resolver)
	return err
}

func netipAddr(ip net.IP) (netip.Addr, bool) {
	if ip == nil {
		return netip.Addr{}, false
	}
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}

func isBlockedWebhookAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return true
	}
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() ||
		addr.Is4In6() {
		return true
	}
	blocked := []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("100.64.0.0/10"),   // carrier-grade NAT
		netip.MustParsePrefix("169.254.0.0/16"),  // link-local / metadata
		netip.MustParsePrefix("192.0.0.0/24"),    // IETF protocol assignments
		netip.MustParsePrefix("192.0.2.0/24"),    // TEST-NET-1
		netip.MustParsePrefix("198.18.0.0/15"),   // benchmarking
		netip.MustParsePrefix("198.51.100.0/24"), // TEST-NET-2
		netip.MustParsePrefix("203.0.113.0/24"),  // TEST-NET-3
		netip.MustParsePrefix("224.0.0.0/4"),     // multicast
		netip.MustParsePrefix("240.0.0.0/4"),     // reserved
		netip.MustParsePrefix("255.255.255.255/32"),
		netip.MustParsePrefix("::/128"),
		netip.MustParsePrefix("::1/128"),
		netip.MustParsePrefix("64:ff9b::/96"),   // NAT64 well-known
		netip.MustParsePrefix("64:ff9b:1::/48"), // NAT64 local
		netip.MustParsePrefix("100::/64"),       // discard
		netip.MustParsePrefix("2001::/32"),      // TEREDO
		netip.MustParsePrefix("2001:10::/28"),   // ORCHID
		netip.MustParsePrefix("2001:db8::/32"),  // documentation
		netip.MustParsePrefix("fc00::/7"),       // ULA
		netip.MustParsePrefix("fe80::/10"),      // link-local
		netip.MustParsePrefix("ff00::/8"),       // multicast
	}
	for _, prefix := range blocked {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// WebhookEventRecord is the immutable payload selected for delivery.
type WebhookEventRecord struct {
	ID         string
	EventType  string
	APIVersion string
	Payload    []byte
}

type WebhookDeliveryEndpoint struct {
	ID              string
	URL             string
	SecretReference []byte
}

type WebhookDeliveryAttempt struct {
	ID            string
	EventID       string
	EndpointID    string
	AttemptNumber int
}

type WebhookDeliveryJob struct {
	OutboxID string
	EventID  string
	WorkerID string
}

type WebhookDeliveryResult struct {
	Status           string
	HTTPStatus       *int
	DurationMillis   int64
	ResponseBodyHash *string
	SafeError        *string
	NextAttemptAt    *time.Time
}

// WebhookDeliveryRepository owns the transaction and lease implementation.
// The use case never holds a database transaction while making an HTTP call.
type WebhookDeliveryRepository interface {
	LoadEvent(ctx context.Context, eventID string) (WebhookEventRecord, error)
	ListDeliveryEndpoints(ctx context.Context, eventID, eventType string) ([]WebhookDeliveryEndpoint, error)
	StartAttempt(ctx context.Context, eventID, endpointID, workerID string, now time.Time, leaseDuration time.Duration, maxAttempts int) (WebhookDeliveryAttempt, bool, error)
	CompleteAttempt(ctx context.Context, attemptID string, result WebhookDeliveryResult) error
	FinalizeEvent(ctx context.Context, outboxID, eventID string, now time.Time) error
}

type WebhookDeliveryConfig struct {
	Timeout       time.Duration
	LeaseDuration time.Duration
	RetryDelay    time.Duration
	MaxAttempts   int
	Now           func() time.Time
	Resolver      WebhookDNSResolver
	Client        WebhookHTTPClient
}

type WebhookDeliveryUsecase struct {
	repository WebhookDeliveryRepository
	protector  WebhookSecretProtector
	config     WebhookDeliveryConfig
}

func NewWebhookDeliveryUsecase(repository WebhookDeliveryRepository, protector WebhookSecretProtector, config WebhookDeliveryConfig) (*WebhookDeliveryUsecase, error) {
	if repository == nil || protector == nil || config.Timeout <= 0 || config.LeaseDuration <= 0 ||
		config.RetryDelay <= 0 || config.MaxAttempts <= 0 || config.Now == nil {
		return nil, errors.New("valid webhook delivery dependencies are required")
	}
	if config.Resolver == nil {
		config.Resolver = systemWebhookDNSResolver{}
	}
	if config.Client == nil {
		config.Client = NewSafeWebhookHTTPClient(config.Timeout, config.Resolver)
	}
	return &WebhookDeliveryUsecase{repository: repository, protector: protector, config: config}, nil
}

func (s *WebhookDeliveryUsecase) RunOnce(ctx context.Context, job WebhookDeliveryJob) error {
	if job.OutboxID == "" || job.EventID == "" || job.WorkerID == "" {
		return errors.New("webhook delivery job is incomplete")
	}
	event, err := s.repository.LoadEvent(ctx, job.EventID)
	if err != nil {
		return fmt.Errorf("loading webhook event: %w", err)
	}
	endpoints, err := s.repository.ListDeliveryEndpoints(ctx, event.ID, event.EventType)
	if err != nil {
		return fmt.Errorf("listing webhook endpoints: %w", err)
	}
	now := s.config.Now().UTC()
	for _, endpoint := range endpoints {
		attempt, started, err := s.repository.StartAttempt(ctx, event.ID, endpoint.ID, job.WorkerID, now,
			s.config.LeaseDuration, s.config.MaxAttempts)
		if err != nil {
			return fmt.Errorf("starting webhook attempt: %w", err)
		}
		if !started {
			continue
		}
		result := s.deliver(ctx, event, endpoint, attempt)
		if err := s.repository.CompleteAttempt(ctx, attempt.ID, result); err != nil {
			return fmt.Errorf("completing webhook attempt: %w", err)
		}
	}
	if err := s.repository.FinalizeEvent(ctx, job.OutboxID, event.ID, s.config.Now().UTC()); err != nil {
		return fmt.Errorf("finalizing webhook event: %w", err)
	}
	return nil
}

func (s *WebhookDeliveryUsecase) deliver(ctx context.Context, event WebhookEventRecord, endpoint WebhookDeliveryEndpoint, attempt WebhookDeliveryAttempt) WebhookDeliveryResult {
	started := time.Now()
	if err := ValidateWebhookDestination(ctx, endpoint.URL, s.config.Resolver); err != nil {
		return terminalWebhookResult(WebhookDeliveryFailed, "webhook destination rejected by policy", started)
	}
	secret, err := s.protector.Unprotect(endpoint.SecretReference)
	if err != nil || secret == "" {
		return terminalWebhookResult(WebhookDeliveryFailed, "webhook signing secret is unavailable", started)
	}
	requestContext, cancel := context.WithTimeout(ctx, s.config.Timeout)
	defer cancel()
	request, err := http.NewRequestWithContext(requestContext, http.MethodPost, endpoint.URL, strings.NewReader(string(event.Payload)))
	if err != nil {
		return terminalWebhookResult(WebhookDeliveryFailed, "webhook request is invalid", started)
	}
	eventID := publicWebhookEventID(event.ID)
	timestamp := s.config.Now().UTC()
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", "KailoPay-Webhook/"+WebhookAPIVersion)
	request.Header.Set("KailoPay-Event-Id", eventID)
	request.Header.Set("KailoPay-Timestamp", strconv.FormatInt(timestamp.Unix(), 10))
	request.Header.Set("KailoPay-Signature", BuildWebhookSignature(eventID, timestamp, event.Payload, []byte(secret)))
	request.Header.Set("KailoPay-Event-Type", event.EventType)
	request.Header.Set("KailoPay-Api-Version", event.APIVersion)
	response, err := s.config.Client.Do(request)
	if err != nil {
		return s.withDuration(ClassifyWebhookDelivery(0, err, attempt.AttemptNumber, s.config.MaxAttempts, timestamp, s.config.RetryDelay), started)
	}
	if response == nil {
		return s.withDuration(ClassifyWebhookDelivery(0, errors.New("empty webhook response"), attempt.AttemptNumber, s.config.MaxAttempts, timestamp, s.config.RetryDelay), started)
	}
	var body []byte
	var readErr error
	if response.Body != nil {
		defer response.Body.Close()
		body, readErr = io.ReadAll(io.LimitReader(response.Body, webhookResponseBodyLimit))
	}
	result := ClassifyWebhookDelivery(response.StatusCode, readErr, attempt.AttemptNumber, s.config.MaxAttempts, timestamp, s.config.RetryDelay)
	hash := sha256.Sum256(body)
	hashValue := base64.RawStdEncoding.EncodeToString(hash[:])
	result.ResponseBodyHash = &hashValue
	return s.withDuration(result, started)
}

func (s *WebhookDeliveryUsecase) withDuration(result WebhookDeliveryResult, started time.Time) WebhookDeliveryResult {
	result.DurationMillis = time.Since(started).Milliseconds()
	return result
}

func terminalWebhookResult(status, message string, started time.Time) WebhookDeliveryResult {
	return WebhookDeliveryResult{Status: status, DurationMillis: time.Since(started).Milliseconds(), SafeError: webhookStringPointer(message)}
}

func publicWebhookEventID(id string) string {
	if strings.HasPrefix(id, "evt_") {
		return id
	}
	return "evt_" + id
}

func webhookStringPointer(value string) *string { return &value }

// ClassifyWebhookDelivery maps a response or network failure into the durable
// state machine. Only timeouts, 408, 429, and 5xx responses are retried.
func ClassifyWebhookDelivery(status int, networkErr error, attempt, maxAttempts int, now time.Time, retryDelay time.Duration) WebhookDeliveryResult {
	result := WebhookDeliveryResult{}
	if status > 0 {
		result.HTTPStatus = &status
	}
	if networkErr == nil && status >= http.StatusOK && status < http.StatusMultipleChoices {
		result.Status = WebhookDeliveryDelivered
		return result
	}
	retryable := networkErr != nil || status == http.StatusRequestTimeout || status == http.StatusConflict ||
		status == http.StatusTooEarly || status == http.StatusTooManyRequests || status >= 500
	if !retryable {
		result.Status = WebhookDeliveryFailed
		result.SafeError = webhookStringPointer("webhook endpoint returned a terminal HTTP response")
		return result
	}
	if attempt >= maxAttempts {
		result.Status = WebhookDeliveryExhausted
		result.SafeError = webhookStringPointer("webhook delivery retry limit reached")
		return result
	}
	result.Status = WebhookDeliveryRetryScheduled
	result.SafeError = webhookStringPointer("webhook delivery will be retried")
	if retryDelay <= 0 {
		retryDelay = time.Second
	}
	shift := attempt - 1
	if shift < 0 {
		shift = 0
	}
	if shift > 6 {
		shift = 6
	}
	delay := retryDelay * time.Duration(1<<shift)
	if delay > time.Hour {
		delay = time.Hour
	}
	next := now.Add(delay)
	result.NextAttemptAt = &next
	return result
}

// NewSafeWebhookHTTPClient disables redirects and environment proxies, resolves
// the destination once, validates every address, and dials only a validated IP
// while preserving the original hostname for Host/TLS SNI/cert verification.
func NewSafeWebhookHTTPClient(timeout time.Duration, resolver WebhookDNSResolver) WebhookHTTPClient {
	if resolver == nil {
		resolver = systemWebhookDNSResolver{}
	}
	return &safeWebhookHTTPClient{base: &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}, resolver: resolver}
}

type safeWebhookHTTPClient struct {
	base     *http.Client
	resolver WebhookDNSResolver
}

func (c *safeWebhookHTTPClient) Do(request *http.Request) (*http.Response, error) {
	ips, _, err := ResolveWebhookDestination(request.Context(), request.URL.String(), c.resolver)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, ErrInvalidWebhookURL
	}
	baseTransport, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, errors.New("webhook HTTP transport is not supported")
	}
	transport := baseTransport.Clone()
	transport.Proxy = nil
	dialer := &net.Dialer{Timeout: c.base.Timeout}
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		port := request.URL.Port()
		if port == "" {
			port = "443"
		}
		// Dial only a pre-validated address; never resolve DNS again.
		return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].String(), port))
	}
	client := *c.base
	client.Transport = transport
	response, err := client.Do(request)
	transport.CloseIdleConnections()
	return response, err
}
