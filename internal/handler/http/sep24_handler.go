package httpapi

import (
	"bytes"
	"context"
	"crypto/subtle"
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/febry3/kailopay-be/internal/entity"
	"github.com/febry3/kailopay-be/internal/handler/middleware"
	"github.com/febry3/kailopay-be/internal/usecase"
	"github.com/gin-gonic/gin"
)

// Sep24Config carries the anchor-facing settings used by discovery and the
// interactive response URL.
type Sep24Config struct {
	DepositAccount        string
	AssetIssuer           string
	DeliveryAssetCode     string
	DeliveryAssetIssuer   string
	NetworkPassphrase     string
	TransferServerURL     string
	QuoteServerURL        string
	FederationURL         string
	WebAuthEndpoint       string
	SigningKey            string
	DepositMinAmountMinor int64
	DepositMaxAmountMinor int64
	CookieSecure          bool
	AllowedOrigins        []string
	AssetAuthRequired     bool
	AssetAuthRevocable    bool
	AssetClawbackEnabled  bool
}

type Sep24Service interface {
	StartDeposit(ctx context.Context, command usecase.Sep24DepositCommand) (usecase.Sep24TransactionView, error)
	StartWithdraw(ctx context.Context, command usecase.Sep24WithdrawCommand) (usecase.Sep24TransactionView, error)
	GetTransaction(ctx context.Context, principal usecase.OrderPrincipal, transactionID string) (usecase.Sep24TransactionView, error)
	ListTransactions(ctx context.Context, principal usecase.OrderPrincipal, limit int) ([]usecase.Sep24TransactionView, error)
}

// Sep24Handler serves discovery and authenticated interactive transaction
// endpoints. Order creation and KYC decisions stay in the application service.
type Sep24Handler struct {
	config   Sep24Config
	logger   *slog.Logger
	service  Sep24Service
	resolver *usecase.FederationResolver

	interactive       usecase.Sep24InteractiveService
	sessionAuth       middleware.SessionAuthenticator
	sep10Auth         middleware.SEP10Authenticator
	sessionCookieName string
}

func NewSep24Handler(service Sep24Service, config Sep24Config, logger *slog.Logger) *Sep24Handler {
	if logger == nil {
		logger = slog.Default()
	}
	return &Sep24Handler{
		config:   config,
		logger:   logger,
		service:  service,
		resolver: &usecase.FederationResolver{DepositAccount: config.DepositAccount},
	}
}

// ConfigureInteractive adds the wallet-authenticated browser hand-off to the
// canonical SEP-24 routes. It does not alter the legacy order-backed service.
func (h *Sep24Handler) ConfigureInteractive(service usecase.Sep24InteractiveService, sessionAuth middleware.SessionAuthenticator, sep10Auth middleware.SEP10Authenticator, sessionCookieName string) {
	h.interactive = service
	h.sessionAuth = sessionAuth
	h.sep10Auth = sep10Auth
	h.sessionCookieName = strings.TrimSpace(sessionCookieName)
	if h.sessionCookieName == "" {
		h.sessionCookieName = middleware.DefaultSessionCookieName
	}
}

// StellarToml serves /.well-known/stellar.toml advertising only implemented
// testnet services.
func (h *Sep24Handler) StellarToml(c *gin.Context) {
	c.Header("Content-Type", "application/x-stellar-toml; charset=utf-8")
	c.String(http.StatusOK, `# KailoPay sandbox/testnet anchor descriptor.
# Every advertised service is implemented on Stellar TESTNET only. This
# anchor handles sandbox funds; it never settles real value.
NETWORK_PASSPHRASE = "%s"
ACCOUNTS = ["%s", "%s"]
VERSION = "0.1.0"
TRANSFER_SERVER_SEP24 = "%s"
ANCHOR_QUOTE_SERVER = "%s"
FEDERATION_SERVER = "%s"
WEB_AUTH_ENDPOINT = "%s"
SIGNING_KEY = "%s"
DOCUMENTATION = "https://github.com/febry3/kailopay-be"
%s`, h.config.NetworkPassphrase, h.config.DepositAccount, h.config.AssetIssuer,
		h.config.TransferServerURL, h.config.QuoteServerURL, h.config.FederationURL,
		h.config.WebAuthEndpoint, h.config.SigningKey, h.stellarTomlCurrencies())
}

func (h *Sep24Handler) stellarTomlCurrencies() string {
	var builder strings.Builder
	if h.config.DeliveryAssetCode == usecase.NativeXLMAssetCode {
		builder.WriteString(`[[CURRENCIES]]
code = "XLM"
status = "test"
desc = "Native XLM delivered through automatic KXLM issuance and clawback on Stellar testnet; sandbox only."
`)
	}
	builder.WriteString(`[[CURRENCIES]]
code = "KXLM"
issuer = "`)
	builder.WriteString(h.config.AssetIssuer)
	builder.WriteString(`"
status = "test"
desc = "KailoPay testnet sandbox asset; not native XLM, not redeemable for XLM, and has no real-world value."
`)
	return builder.String()
}

// Federation resolves synthetic demo names to the deposit account with the
// name used as memo. Unknown or malformed queries return 404 per SEP style.
func (h *Sep24Handler) Federation(c *gin.Context) {
	q := c.Query("q")
	address, memo, ok := h.resolver.Resolve(q)
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "unrecognized federation name"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"stellar_address": address, "memo": memo, "memo_type": "text"})
}

// SEP-24 amount bounds are expressed in KXLM units, as the protocol requires.
// KailoPay quotes IDR internally, but wallets compare /info against the asset
// amounts they send, so advertising fiat minor units here would be wrong.
const (
	sep24DepositMinAsset  = "0.1"
	sep24DepositMaxAsset  = "1000"
	sep24WithdrawMinAsset = "0.1"
	sep24WithdrawMaxAsset = "1000"
)

// Info returns the static SEP-24 info payload.
func (h *Sep24Handler) Info(c *gin.Context) {
	deliveryCode := strings.TrimSpace(h.config.DeliveryAssetCode)
	if deliveryCode == "" {
		deliveryCode = usecase.KXLMAssetCode
	}
	deliveryIssuer := strings.TrimSpace(h.config.DeliveryAssetIssuer)
	if deliveryCode == usecase.NativeXLMAssetCode {
		deliveryIssuer = ""
	}
	depositInfo := gin.H{
		"enabled": true, "min_amount": sep24DepositMinAsset,
		"max_amount": sep24DepositMaxAsset,
		"fee_fixed":  0, "fee_percent": 0,
	}
	// Native XLM has no issuer, authorization, or clawback trustline. Only the
	// issued KXLM asset can disclose those properties.
	if deliveryCode != usecase.NativeXLMAssetCode {
		depositInfo["issuer"] = deliveryIssuer
		depositInfo["auth_required"] = h.config.AssetAuthRequired
		depositInfo["auth_revocable"] = h.config.AssetAuthRevocable
		depositInfo["clawback_enabled"] = h.config.AssetClawbackEnabled
	}
	c.JSON(http.StatusOK, gin.H{
		"deposit": gin.H{deliveryCode: depositInfo},
		"withdraw": gin.H{usecase.KXLMAssetCode: gin.H{
			"enabled": true, "min_amount": sep24WithdrawMinAsset,
			"max_amount": sep24WithdrawMaxAsset,
			"fee_fixed":  0, "fee_percent": 0,
			"issuer": h.config.AssetIssuer,
		}},
	})
}

// Deposit starts an authenticated SEP-24 deposit and maps it to an on-ramp
// order. The standard multipart form is accepted; amount_minor is the
// sandbox-specific IDR input required by the KailoPay quote flow.
func (h *Sep24Handler) Deposit(c *gin.Context) {
	principal, ok := middleware.OrderPrincipal(c.Request.Context())
	if !ok {
		writeAuthError(c, http.StatusUnauthorized)
		return
	}
	amount, err := parseIDRMinor(sep24FormValue(c, "amount_minor"))
	if err != nil {
		// Keep the legacy query-only asset_code compatibility without allowing
		// account or amount data to arrive through a URL.
		h.writeError(c, "starting SEP-24 deposit", usecase.ErrSEP24InvalidRequest)
		return
	}
	if !h.assetIssuerMatches(c, usecase.Sep24KindDeposit) {
		h.writeError(c, "starting SEP-24 deposit", usecase.ErrSEP24InvalidRequest)
		return
	}
	destination := sep24FormValue(c, "account")
	view, err := h.service.StartDeposit(c.Request.Context(), usecase.Sep24DepositCommand{
		Principal:      principal,
		WalletAccount:  destination,
		QuoteID:        sep24FormValue(c, "quote_id"),
		IdempotencyKey: c.GetHeader("Idempotency-Key"),
		AssetCode:      sep24AssetCode(c),
		AmountMinor:    entity.IDR(amount),
		Destination:    destination,
		Memo:           sep24FormValue(c, "memo"),
		PaymentMethod:  entity.PaymentMethod(sep24FormValue(c, "payment_method")),
	})
	if err != nil {
		h.writeError(c, "starting SEP-24 deposit", err)
		return
	}
	h.writeInteractiveResponse(c, view)
}

// Withdraw starts an authenticated SEP-24 withdrawal and maps it to an
// off-ramp order. The order's persisted deposit memo is returned by polling.
func (h *Sep24Handler) Withdraw(c *gin.Context) {
	principal, ok := middleware.OrderPrincipal(c.Request.Context())
	if !ok {
		writeAuthError(c, http.StatusUnauthorized)
		return
	}
	if !h.assetIssuerMatches(c, usecase.Sep24KindWithdraw) {
		h.writeError(c, "starting SEP-24 withdrawal", usecase.ErrSEP24InvalidRequest)
		return
	}
	view, err := h.service.StartWithdraw(c.Request.Context(), usecase.Sep24WithdrawCommand{
		Principal:        principal,
		WalletAccount:    sep24FormValue(c, "account"),
		QuoteID:          sep24FormValue(c, "quote_id"),
		IdempotencyKey:   c.GetHeader("Idempotency-Key"),
		AssetCode:        sep24AssetCode(c),
		AssetAmount:      sep24FormValue(c, "amount"),
		DestinationToken: sep24FormValue(c, "destination_token"),
	})
	if err != nil {
		h.writeError(c, "starting SEP-24 withdrawal", err)
		return
	}
	h.writeInteractiveResponse(c, view)
}

// InteractiveDeposit starts the wallet-owned session. The SEP-10 middleware
// has already authenticated the wallet account before this method runs.
func (h *Sep24Handler) InteractiveDeposit(c *gin.Context) {
	principal, ok := middleware.SEP10Principal(c.Request.Context())
	if !ok || h.interactive == nil {
		writeAuthError(c, http.StatusUnauthorized)
		return
	}
	request, err := parseInteractiveRequest(c, usecase.Sep24KindDeposit)
	if err != nil {
		h.writeError(c, "starting SEP-24 interactive deposit", usecase.ErrSEP24InvalidRequest)
		return
	}
	view, err := h.interactive.Start(c.Request.Context(), principal, request)
	if err != nil {
		h.writeError(c, "starting SEP-24 interactive deposit", err)
		return
	}
	h.writeInteractiveSessionResponse(c, view)
}

// InteractiveWithdraw starts the wallet-owned withdrawal session without
// creating an off-ramp order. The order is created only after browser
// linking and KYC completion.
func (h *Sep24Handler) InteractiveWithdraw(c *gin.Context) {
	principal, ok := middleware.SEP10Principal(c.Request.Context())
	if !ok || h.interactive == nil {
		writeAuthError(c, http.StatusUnauthorized)
		return
	}
	request, err := parseInteractiveRequest(c, usecase.Sep24KindWithdraw)
	if err != nil {
		h.writeError(c, "starting SEP-24 interactive withdrawal", usecase.ErrSEP24InvalidRequest)
		return
	}
	view, err := h.interactive.Start(c.Request.Context(), principal, request)
	if err != nil {
		h.writeError(c, "starting SEP-24 interactive withdrawal", err)
		return
	}
	h.writeInteractiveSessionResponse(c, view)
}

// Transaction returns the current persisted order state for an owned SEP-24
// mapping. Client-supplied internal status values are intentionally ignored.
func (h *Sep24Handler) Transaction(c *gin.Context) {
	principal, ok := middleware.OrderPrincipal(c.Request.Context())
	if !ok {
		writeAuthError(c, http.StatusUnauthorized)
		return
	}
	transactionID := strings.TrimSpace(c.Query("id"))
	if transactionID == "" {
		h.writeError(c, "getting SEP-24 transaction", usecase.ErrSEP24InvalidRequest)
		return
	}
	view, err := h.service.GetTransaction(c.Request.Context(), principal, transactionID)
	if err != nil {
		h.writeError(c, "getting SEP-24 transaction", err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"transaction": h.publicTransaction(view)})
}

// Transactions returns the authenticated owner's SEP-24 transaction history.
func (h *Sep24Handler) Transactions(c *gin.Context) {
	principal, ok := middleware.OrderPrincipal(c.Request.Context())
	if !ok {
		writeAuthError(c, http.StatusUnauthorized)
		return
	}
	limit, err := parseLimit(c.Query("limit"))
	if err != nil {
		h.writeError(c, "listing SEP-24 transactions", usecase.ErrSEP24InvalidRequest)
		return
	}
	views, err := h.service.ListTransactions(c.Request.Context(), principal, limit)
	if err != nil {
		h.writeError(c, "listing SEP-24 transactions", err)
		return
	}
	transactions := make([]gin.H, 0, len(views))
	for _, view := range views {
		transactions = append(transactions, h.publicTransaction(view))
	}
	c.JSON(http.StatusOK, gin.H{"transactions": transactions})
}

func (h *Sep24Handler) WalletTransaction(c *gin.Context) {
	principal, ok := middleware.SEP10Principal(c.Request.Context())
	service, serviceOK := h.service.(interface {
		GetWalletTransactionByIdentifier(context.Context, string, string) (usecase.Sep24TransactionView, error)
	})
	if !ok || !serviceOK {
		writeAuthError(c, http.StatusUnauthorized)
		return
	}
	identifiers := []string{strings.TrimSpace(c.Query("id")), strings.TrimSpace(c.Query("stellar_transaction_id")), strings.TrimSpace(c.Query("external_transaction_id"))}
	identifier := ""
	for _, candidate := range identifiers {
		if candidate != "" {
			if identifier != "" {
				h.writeError(c, "getting wallet SEP-24 transaction", usecase.ErrSEP24InvalidRequest)
				return
			}
			identifier = candidate
		}
	}
	if identifier == "" {
		h.writeError(c, "getting wallet SEP-24 transaction", usecase.ErrSEP24InvalidRequest)
		return
	}
	view, err := service.GetWalletTransactionByIdentifier(c.Request.Context(), principal.Account, identifier)
	if err != nil {
		h.writeError(c, "getting wallet SEP-24 transaction", err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"transaction": h.publicTransaction(view)})
}

func (h *Sep24Handler) WalletTransactions(c *gin.Context) {
	principal, ok := middleware.SEP10Principal(c.Request.Context())
	service, serviceOK := h.service.(interface {
		ListWalletTransactions(context.Context, string, int) ([]usecase.Sep24TransactionView, error)
	})
	if !ok || !serviceOK {
		writeAuthError(c, http.StatusUnauthorized)
		return
	}
	limit, err := parseLimit(c.Query("limit"))
	if err != nil {
		h.writeError(c, "listing wallet SEP-24 transactions", usecase.ErrSEP24InvalidRequest)
		return
	}
	var views []usecase.Sep24TransactionView
	if filteredService, filteredOK := h.service.(interface {
		ListWalletTransactionsFiltered(context.Context, string, usecase.Sep24HistoryFilter) ([]usecase.Sep24TransactionView, error)
	}); filteredOK {
		var noOlderThan *time.Time
		if raw := strings.TrimSpace(c.Query("no_older_than")); raw != "" {
			parsed, parseErr := time.Parse(time.RFC3339, raw)
			if parseErr != nil {
				h.writeError(c, "listing wallet SEP-24 transactions", usecase.ErrSEP24InvalidRequest)
				return
			}
			noOlderThan = &parsed
		}
		views, err = filteredService.ListWalletTransactionsFiltered(c.Request.Context(), principal.Account, usecase.Sep24HistoryFilter{
			AssetCode: c.Query("asset_code"), Kind: c.Query("kind"), Limit: limit,
			NoOlderThan: noOlderThan, PagingID: c.Query("paging_id"),
		})
	} else {
		views, err = service.ListWalletTransactions(c.Request.Context(), principal.Account, limit)
	}
	if err != nil {
		h.writeError(c, "listing wallet SEP-24 transactions", err)
		return
	}
	transactions := make([]gin.H, 0, len(views))
	for _, view := range views {
		transactions = append(transactions, h.publicTransaction(view))
	}
	c.JSON(http.StatusOK, gin.H{"transactions": transactions})
}

// Interactive gives the wallet's browser a small authenticated projection of
// the same transaction. A production wallet should use SEP-10/SEP-45 for the
// browser hand-off; the sandbox bridge uses the existing order principal.
func (h *Sep24Handler) Interactive(c *gin.Context) {
	if h.interactive != nil {
		h.interactivePage(c)
		return
	}
	principal, ok := middleware.OrderPrincipal(c.Request.Context())
	if !ok {
		writeAuthError(c, http.StatusUnauthorized)
		return
	}
	transactionID := strings.TrimSpace(c.Param("id"))
	view, err := h.service.GetTransaction(c.Request.Context(), principal, transactionID)
	if err != nil {
		h.writeError(c, "getting SEP-24 interactive transaction", err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"environment":  "sandbox",
		"network":      usecase.StellarTestnetNetwork,
		"kyc_required": false,
		"transaction":  h.publicTransaction(view),
	})
}

// InteractiveComplete handles the form posted by the browser page. The
// cookie is intentionally authenticated here because the initial interactive
// URL must remain usable before a retail session exists.
func (h *Sep24Handler) InteractiveComplete(c *gin.Context) {
	if h.interactive == nil {
		writeAuthError(c, http.StatusUnauthorized)
		return
	}
	if !h.interactiveRequestAllowed(c) {
		h.writeError(c, "completing SEP-24 interactive transaction", usecase.ErrSEP24InvalidRequest)
		return
	}
	cookieToken, ok := h.interactiveCookieToken(c)
	if !ok || !h.csrfTokenValid(c, cookieToken) {
		writeAuthError(c, http.StatusForbidden)
		return
	}
	user, ok := h.currentInteractiveUser(c)
	if !ok {
		if wantsJSON(c) {
			writeAuthError(c, http.StatusUnauthorized)
			return
		}
		h.writeInteractiveHTML(c, usecase.Sep24InteractiveView{ID: strings.TrimSpace(c.Param("id"))}, "Sign in to KailoPay to continue.", false, "")
		return
	}
	if _, err := h.interactive.Link(c.Request.Context(), c.Param("id"), user); err != nil {
		h.writeError(c, "linking SEP-24 interactive session", err)
		return
	}
	input := usecase.Sep24InteractiveCompletion{
		DestinationToken: sep24FormValue(c, "destination_token"),
		AssetAmount:      sep24FormValue(c, "amount"),
	}
	if raw := strings.TrimSpace(sep24FormValue(c, "amount_minor")); raw != "" {
		amount, parseErr := parseIDRMinor(raw)
		if parseErr != nil {
			h.writeError(c, "completing SEP-24 interactive transaction", usecase.ErrSEP24InvalidRequest)
			return
		}
		input.AmountMinor = entity.IDR(amount)
	}
	view, err := h.interactive.Complete(c.Request.Context(), c.Param("id"), user, input)
	if err != nil {
		h.writeError(c, "completing SEP-24 interactive transaction", err)
		return
	}
	if wantsJSON(c) {
		c.JSON(http.StatusOK, gin.H{
			"environment": "sandbox",
			"network":     usecase.StellarTestnetNetwork,
			"transaction": h.publicTransaction(view),
		})
		return
	}
	h.writeInteractiveHTML(c, usecase.Sep24InteractiveView{ID: view.ID, Kind: view.Kind, Status: view.Status, KYCStatus: string(usecase.KYCStatusApproved)}, "The transaction has been linked. This is a Stellar testnet sandbox; no real IDR moved.", false, "")
}

func (h *Sep24Handler) interactivePage(c *gin.Context) {
	transactionID := strings.TrimSpace(c.Param("id"))
	c.Header("Cache-Control", "no-store")
	c.Header("Pragma", "no-cache")
	c.Header("Referrer-Policy", "no-referrer")

	// The URL token is single-use. Exchanging it sets an HttpOnly cookie and
	// redirects to a token-free URL so the credential never stays in browser
	// history, logs, or the Referer header.
	if token := strings.TrimSpace(c.Query("token")); token != "" {
		view, cookieToken, err := h.interactive.ExchangeBrowserToken(c.Request.Context(), transactionID, token)
		if err != nil {
			h.writeError(c, "exchanging SEP-24 browser token", err)
			return
		}
		h.setInteractiveCookie(c, cookieToken)
		if wantsJSON(c) {
			h.writeInteractiveJSON(c, view, h.csrfToken(transactionID, cookieToken), "")
			return
		}
		c.Redirect(http.StatusSeeOther, h.interactiveURL(transactionID))
		return
	}

	cookieToken, ok := h.interactiveCookieToken(c)
	if !ok {
		h.writeError(c, "loading SEP-24 interactive transaction", usecase.ErrSEP24InteractiveNotFound)
		return
	}
	view, err := h.interactive.LoadBrowser(c.Request.Context(), transactionID, cookieToken)
	if err != nil {
		h.writeError(c, "loading SEP-24 interactive transaction", err)
		return
	}
	// A GET must never link or complete: both are state mutations and would
	// let a cross-site image or prefetch advance another user's transfer.
	message := "Sign in to KailoPay to continue."
	if user, authenticated := h.currentInteractiveUser(c); authenticated {
		message = "Complete identity verification to continue."
		_ = user
	}
	csrf := h.csrfToken(transactionID, cookieToken)
	if wantsJSON(c) {
		response := gin.H{
			"environment":  "sandbox",
			"network":      usecase.StellarTestnetNetwork,
			"kyc_required": view.KYCRequired,
			"interactive":  view,
			"csrf_token":   csrf,
		}
		if view.Transaction != nil {
			response["transaction"] = h.publicTransaction(*view.Transaction)
		}
		c.JSON(http.StatusOK, response)
		return
	}
	h.writeInteractiveHTML(c, view, message, true, csrf)
}

func (h *Sep24Handler) writeInteractiveJSON(c *gin.Context, view usecase.Sep24InteractiveView, csrf, message string) {
	response := gin.H{
		"environment":  "sandbox",
		"network":      usecase.StellarTestnetNetwork,
		"kyc_required": view.KYCRequired,
		"interactive":  view,
		"csrf_token":   csrf,
	}
	if message != "" {
		response["message"] = message
	}
	c.JSON(http.StatusOK, response)
}

func (h *Sep24Handler) sep10Principal(c *gin.Context) (usecase.SEP10Principal, bool) {
	if principal, ok := middleware.SEP10Principal(c.Request.Context()); ok {
		return principal, true
	}
	if h.sep10Auth == nil {
		return usecase.SEP10Principal{}, false
	}
	parts := strings.Fields(c.GetHeader("Authorization"))
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return usecase.SEP10Principal{}, false
	}
	principal, err := h.sep10Auth.Authenticate(c.Request.Context(), parts[1])
	if err != nil {
		return usecase.SEP10Principal{}, false
	}
	return principal, true
}

func (h *Sep24Handler) currentInteractiveUser(c *gin.Context) (usecase.AuthenticatedUser, bool) {
	if user, ok := middleware.AuthenticatedUser(c.Request.Context()); ok {
		return user, true
	}
	if h.sessionAuth == nil {
		return usecase.AuthenticatedUser{}, false
	}
	rawToken, err := c.Cookie(h.sessionCookieName)
	if err != nil || strings.TrimSpace(rawToken) == "" {
		return usecase.AuthenticatedUser{}, false
	}
	user, err := h.sessionAuth.Authenticate(c.Request.Context(), rawToken)
	if err != nil {
		return usecase.AuthenticatedUser{}, false
	}
	return user, true
}

func (h *Sep24Handler) writeInteractiveSessionResponse(c *gin.Context, view usecase.Sep24InteractiveView) {
	c.JSON(http.StatusOK, gin.H{
		"type":         usecase.Sep24InteractiveResponseType,
		"url":          view.URL,
		"id":           view.ID,
		"kyc_required": view.KYCRequired,
		"environment":  "sandbox",
		"network":      usecase.StellarTestnetNetwork,
	})
}

func (h *Sep24Handler) writeInteractiveHTML(c *gin.Context, view usecase.Sep24InteractiveView, message string, showForm bool, csrf string) {
	type interactivePageData struct {
		ID             string
		Kind           string
		Status         string
		KYCStatus      string
		Message        string
		ShowForm       bool
		NeedsReference bool
		CSRF           string
		NeedsAmount    bool
	}
	data := interactivePageData{
		ID:             view.ID,
		Kind:           view.Kind,
		Status:         view.Status,
		KYCStatus:      view.KYCStatus,
		Message:        message,
		ShowForm:       showForm,
		NeedsReference: view.Kind == usecase.Sep24KindWithdraw,
		CSRF:           csrf,
		NeedsAmount:    showForm && view.Kind == usecase.Sep24KindDeposit && view.AmountMinor <= 0,
	}
	const page = `<!doctype html><html><head><meta charset="utf-8"><title>KailoPay sandbox transfer</title></head><body><main><h1>KailoPay sandbox transfer</h1><p>{{.Message}}</p><p>Stellar testnet only. No real IDR moves. Off-ramp destinations are synthetic sandbox references.</p>{{if .ID}}<p>Transaction: <code>{{.ID}}</code></p>{{end}}{{if .KYCStatus}}<p>KYC status: <strong>{{.KYCStatus}}</strong></p>{{end}}{{if .ShowForm}}<form method="post"><input type="hidden" name="_csrf" value="{{.CSRF}}">{{if .NeedsAmount}}<label>Amount in IDR minor units <input name="amount_minor" inputmode="numeric" required></label>{{end}}<label>{{if .NeedsReference}}Sandbox payout reference <input name="destination_token" required>{{else}}Continue{{end}}</label><button type="submit">Continue</button></form>{{end}}</main></body></html>`
	parsed, err := template.New("sep24-interactive").Parse(page)
	if err != nil {
		h.logger.ErrorContext(c.Request.Context(), "rendering SEP-24 interactive page", slog.Any("error", err))
		c.Status(http.StatusInternalServerError)
		return
	}
	var body bytes.Buffer
	if err := parsed.Execute(&body, data); err != nil {
		h.logger.ErrorContext(c.Request.Context(), "writing SEP-24 interactive page", slog.Any("error", err))
		c.Status(http.StatusInternalServerError)
		return
	}
	c.Data(http.StatusOK, "text/html; charset=utf-8", body.Bytes())
}

func (h *Sep24Handler) writeInteractiveResponse(c *gin.Context, view usecase.Sep24TransactionView) {
	response := gin.H{
		"type":         usecase.Sep24InteractiveResponseType,
		"url":          h.interactiveURL(view.ID),
		"id":           view.ID,
		"kyc_required": false,
		"environment":  "sandbox",
		"network":      usecase.StellarTestnetNetwork,
	}
	if paymentLinkURL := sep24PaymentLinkURL(view); paymentLinkURL != "" {
		response["payment_link_url"] = paymentLinkURL
	}
	c.JSON(http.StatusOK, response)
}

const (
	sep24InteractiveCookie     = "kailopay_sep24_session"
	sep24InteractiveCookiePath = "/sep24/interactive"
)

func (h *Sep24Handler) setInteractiveCookie(c *gin.Context, token string) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     sep24InteractiveCookie,
		Value:    token,
		Path:     sep24InteractiveCookiePath,
		MaxAge:   15 * 60,
		HttpOnly: true,
		Secure:   h.config.CookieSecure,
		SameSite: http.SameSiteStrictMode,
	})
}

func (h *Sep24Handler) interactiveCookieToken(c *gin.Context) (string, bool) {
	token, err := c.Cookie(sep24InteractiveCookie)
	if err != nil || strings.TrimSpace(token) == "" {
		return "", false
	}
	return strings.TrimSpace(token), true
}

func (h *Sep24Handler) csrfToken(transactionID, cookieToken string) string {
	type csrfIssuer interface {
		InteractiveCSRFToken(string, string) string
	}
	issuer, ok := h.interactive.(csrfIssuer)
	if !ok {
		return ""
	}
	return issuer.InteractiveCSRFToken(transactionID, cookieToken)
}

func (h *Sep24Handler) csrfTokenValid(c *gin.Context, cookieToken string) bool {
	expected := h.csrfToken(strings.TrimSpace(c.Param("id")), cookieToken)
	provided := strings.TrimSpace(c.PostForm("_csrf"))
	if expected == "" || provided == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(expected), []byte(provided)) == 1
}

// interactiveRequestAllowed enforces same-site posting. The browser sends
// Origin for form posts and Referer for older clients; at least one must match
// the anchor origin or a configured frontend origin.
func (h *Sep24Handler) interactiveRequestAllowed(c *gin.Context) bool {
	allowed := make([]string, 0, len(h.config.AllowedOrigins)+1)
	allowed = append(allowed, h.config.AllowedOrigins...)
	if anchor, ok := requestOrigin(h.config.TransferServerURL); ok {
		allowed = append(allowed, anchor)
	}
	for _, candidate := range []string{c.GetHeader("Origin"), c.GetHeader("Referer")} {
		candidate = strings.TrimSpace(candidate)
		if candidate == "" {
			continue
		}
		if originMatches(candidate, allowed) {
			return true
		}
		return false
	}
	return false
}

func requestOrigin(raw string) (string, bool) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", false
	}
	return strings.ToLower(parsed.Scheme) + "://" + strings.ToLower(parsed.Host), true
}

func originMatches(raw string, allowed []string) bool {
	candidate, ok := requestOrigin(raw)
	if !ok {
		return false
	}
	for _, entry := range allowed {
		normalized, normalizedOK := requestOrigin(entry)
		if normalizedOK && normalized == candidate {
			return true
		}
	}
	return false
}

func (h *Sep24Handler) interactiveURL(transactionID string) string {
	base := strings.TrimRight(h.config.TransferServerURL, "/")
	return base + "/interactive/" + url.PathEscape(transactionID)
}

func (h *Sep24Handler) publicTransaction(view usecase.Sep24TransactionView) gin.H {
	kind := view.Kind
	if kind == usecase.Sep24KindWithdraw {
		kind = "withdrawal"
	}
	transaction := gin.H{
		"id":         view.ID,
		"kind":       kind,
		"status":     view.Status,
		"started_at": view.Order.CreatedAt,
		"updated_at": view.Order.UpdatedAt,
	}
	if view.QuoteID != "" {
		transaction["quote_id"] = view.QuoteID
	}
	if view.StellarTransactionID != "" {
		transaction["stellar_transaction_id"] = view.StellarTransactionID
	}
	if view.ExternalTransactionID != "" {
		transaction["external_transaction_id"] = view.ExternalTransactionID
		disclosure := usecase.SandboxPayoutDisclosureForRetirementStatus("")
		if view.Order.Payout != nil {
			disclosure = view.Order.Payout.Disclosure
		}
		transaction["sandbox_disclosure"] = disclosure
	}
	if view.Kind == usecase.Sep24KindDeposit {
		transaction["amount_in"] = strconv.FormatInt(int64(view.Order.FiatAmountMinor), 10)
		transaction["amount_out"] = view.Order.AssetAmount.String()
		transaction["amount_out_asset"] = view.Order.AssetCode
		if view.Order.AssetIssuer != "" {
			transaction["amount_out_asset_issuer"] = view.Order.AssetIssuer
		}
	}
	transaction["amount_fee"] = "0"
	transaction["refunded"] = false
	transaction["more_info_url"] = h.interactiveURL(view.ID)
	if view.Order.Status == entity.OrderStatusCompleted {
		transaction["completed_at"] = view.Order.UpdatedAt.UTC().Format(time.RFC3339)
	}
	if view.Status == "error" {
		transaction["message"] = sep24FailureMessage(view.Order.FailureCode)
	}
	if view.Kind == usecase.Sep24KindDeposit && view.Order.StellarMemo != "" {
		transaction["deposit_memo"] = view.Order.StellarMemo
		transaction["deposit_memo_type"] = "text"
	}
	if paymentLinkURL := sep24PaymentLinkURL(view); paymentLinkURL != "" {
		transaction["payment_link_url"] = paymentLinkURL
	}
	if view.Order.StellarTransactionHash != "" {
		if view.Kind == usecase.Sep24KindWithdraw {
			transaction["stellar_retirement_transaction_id"] = view.Order.StellarTransactionHash
		} else {
			// A deposit settlement hash proves the buyer payment; it is never a
			// retirement or internal redemption operation.
			transaction["stellar_transaction_id"] = view.Order.StellarTransactionHash
		}
	}
	if view.Order.DepositTransactionHash != "" {
		transaction["stellar_transaction_id"] = view.Order.DepositTransactionHash
	}
	if view.Kind == usecase.Sep24KindWithdraw {
		transaction["withdraw_anchor_account"] = h.config.DepositAccount
		transaction["withdraw_memo"] = view.Order.StellarMemo
		transaction["withdraw_memo_type"] = "text"
		transaction["amount_in"] = view.Order.AssetAmount.String()
		transaction["amount_in_asset"] = view.Order.AssetCode
		if view.Order.AssetIssuer != "" {
			transaction["amount_in_asset_issuer"] = view.Order.AssetIssuer
		}
		transaction["amount_out"] = strconv.FormatInt(int64(view.Order.FiatAmountMinor), 10)
	}
	return transaction
}

func sep24PaymentLinkURL(view usecase.Sep24TransactionView) string {
	if view.Kind != usecase.Sep24KindDeposit || view.Order.Checkout == nil {
		return ""
	}
	return strings.TrimSpace(view.Order.Checkout.PaymentLinkURL)
}

type sep24InteractiveRequestBody struct {
	AssetCode        string `json:"asset_code"`
	AmountMinor      int64  `json:"amount_minor"`
	Amount           string `json:"amount"`
	Account          string `json:"account"`
	Memo             string `json:"memo"`
	PaymentMethod    string `json:"payment_method"`
	DestinationToken string `json:"destination_token"`
	QuoteID          string `json:"quote_id"`
}

func parseInteractiveRequest(c *gin.Context, kind string) (usecase.Sep24InteractiveRequest, error) {
	input := sep24InteractiveRequestBody{
		AssetCode:        sep24FormValue(c, "asset_code"),
		AmountMinor:      parseOptionalInt64(sep24FormValue(c, "amount_minor")),
		Amount:           sep24FormValue(c, "amount"),
		Account:          sep24FormValue(c, "account"),
		Memo:             sep24FormValue(c, "memo"),
		PaymentMethod:    sep24FormValue(c, "payment_method"),
		DestinationToken: sep24FormValue(c, "destination_token"),
		QuoteID:          sep24FormValue(c, "quote_id"),
	}
	if strings.Contains(strings.ToLower(c.GetHeader("Content-Type")), "application/json") {
		var body sep24InteractiveRequestBody
		if err := c.ShouldBindJSON(&body); err != nil {
			return usecase.Sep24InteractiveRequest{}, err
		}
		input = body
	}
	amountMinor := input.AmountMinor
	if amountMinor == 0 && strings.TrimSpace(input.Amount) != "" && kind == usecase.Sep24KindDeposit {
		parsed, err := parseIDRMinor(input.Amount)
		if err != nil {
			return usecase.Sep24InteractiveRequest{}, err
		}
		amountMinor = parsed
	}
	return usecase.Sep24InteractiveRequest{
		Kind:             kind,
		AssetCode:        strings.TrimSpace(input.AssetCode),
		AmountMinor:      entity.IDR(amountMinor),
		AssetAmount:      strings.TrimSpace(input.Amount),
		Account:          strings.TrimSpace(input.Account),
		Memo:             strings.TrimSpace(input.Memo),
		PaymentMethod:    entity.PaymentMethod(strings.TrimSpace(input.PaymentMethod)),
		DestinationToken: strings.TrimSpace(input.DestinationToken),
		QuoteID:          strings.TrimSpace(input.QuoteID),
		IdempotencyKey:   strings.TrimSpace(c.GetHeader("Idempotency-Key")),
	}, nil
}

func parseOptionalInt64(value string) int64 {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0
	}
	return parsed
}

func wantsJSON(c *gin.Context) bool {
	if strings.EqualFold(strings.TrimSpace(c.Query("format")), "json") {
		return true
	}
	return strings.Contains(strings.ToLower(c.GetHeader("Accept")), "application/json")
}

func parseIDRMinor(value string) (int64, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, errors.New("missing idr amount")
	}
	amount, err := strconv.ParseInt(value, 10, 64)
	if err != nil || amount <= 0 {
		return 0, errors.New("invalid idr amount")
	}
	return amount, nil
}

func parseLimit(value string) (int, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 20, nil
	}
	limit, err := strconv.Atoi(value)
	if err != nil || limit < 1 || limit > 100 {
		return 0, errors.New("invalid limit")
	}
	return limit, nil
}

func sep24FormValue(c *gin.Context, key string) string {
	return strings.TrimSpace(c.PostForm(key))
}

func (h *Sep24Handler) assetIssuerMatches(c *gin.Context, kind string) bool {
	issuer := strings.TrimSpace(sep24FormValue(c, "asset_issuer"))
	if kind == usecase.Sep24KindDeposit && h.config.DeliveryAssetCode == usecase.NativeXLMAssetCode {
		// Native XLM has no issuer; an issuer claim is a client error.
		return issuer == ""
	}
	return issuer == "" || issuer == h.config.AssetIssuer
}

func sep24FailureMessage(code string) string {
	switch code {
	case "checkout_unknown":
		return "The payment status is being reconciled with the provider."
	case "":
		return "The transaction failed. No funds moved."
	default:
		return "The transaction failed and is safe to retry."
	}
}

func sep24AssetCode(c *gin.Context) string {
	if assetCode := sep24FormValue(c, "asset_code"); assetCode != "" {
		return assetCode
	}
	return strings.TrimSpace(c.Query("asset_code"))
}

func (h *Sep24Handler) writeError(c *gin.Context, operation string, err error) {
	code, status := sep24ErrorMapping(err)
	if code == "" {
		h.logger.ErrorContext(c.Request.Context(), operation+" failed", slog.Any("error", err))
		code, status = "EXTERNAL_SERVICE_UNAVAILABLE", http.StatusServiceUnavailable
	}
	message := sep24PublicErrorMessage(code)
	c.JSON(status, gin.H{"error": message, "request_id": middleware.RequestIDFromContext(c)})
}

func sep24ErrorMapping(err error) (string, int) {
	switch {
	case errors.Is(err, usecase.ErrSEP24InvalidRequest), errors.Is(err, usecase.ErrInvalidCommand), errors.Is(err, usecase.ErrInvalidWithdrawal), errors.Is(err, usecase.ErrInvalidDestination):
		return "INVALID_REQUEST", http.StatusBadRequest
	case errors.Is(err, usecase.ErrSEP24TransactionNotFound), errors.Is(err, usecase.ErrOrderNotFound), errors.Is(err, usecase.ErrSEP24InteractiveNotFound):
		return "TRANSACTION_NOT_FOUND", http.StatusNotFound
	case errors.Is(err, usecase.ErrSEP24InteractiveExpired):
		return "TRANSACTION_EXPIRED", http.StatusGone
	case errors.Is(err, usecase.ErrSEP24InteractiveUserMismatch), errors.Is(err, usecase.ErrSEP24InteractiveWalletMismatch):
		return "AUTHENTICATION_REQUIRED", http.StatusForbidden
	case errors.Is(err, usecase.ErrKYCRequired):
		return "KYC_REQUIRED", http.StatusForbidden
	case errors.Is(err, usecase.ErrAmountOutOfRange):
		return "AMOUNT_OUT_OF_RANGE", http.StatusUnprocessableEntity
	case errors.Is(err, usecase.ErrIdempotencyConflict), errors.Is(err, usecase.ErrSEP24TransactionConflict), errors.Is(err, usecase.ErrSEP24InteractiveConflict), errors.Is(err, usecase.ErrSEP24InteractiveCompleted):
		return "CONFLICT", http.StatusConflict
	case errors.Is(err, usecase.ErrCheckoutUnknown):
		return "TRANSACTION_PENDING_RECONCILIATION", http.StatusAccepted
	default:
		return "", 0
	}
}

func sep24PublicErrorMessage(code string) string {
	switch code {
	case "INVALID_REQUEST":
		return "The SEP-24 request is invalid."
	case "TRANSACTION_NOT_FOUND":
		return "The transaction does not exist or is not visible to this authenticated owner."
	case "TRANSACTION_EXPIRED":
		return "The interactive transaction has expired."
	case "AUTHENTICATION_REQUIRED":
		return "Authenticate the wallet and KailoPay account before continuing."
	case "KYC_REQUIRED":
		return "Complete identity verification before using this feature."
	case "AMOUNT_OUT_OF_RANGE":
		return "The requested amount is outside the supported range."
	case "CONFLICT":
		return "The transaction conflicts with an existing request."
	case "TRANSACTION_PENDING_RECONCILIATION":
		return "The transaction is pending external reconciliation."
	default:
		return "An external service is temporarily unavailable."
	}
}
