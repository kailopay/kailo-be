package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/febry3/kailopay-be/internal/entity"
	"github.com/febry3/kailopay-be/internal/handler/middleware"
	"github.com/febry3/kailopay-be/internal/usecase"
	"github.com/gin-gonic/gin"
)

type sep24HandlerServiceFake struct {
	depositCommand       usecase.Sep24DepositCommand
	withdrawCommand      usecase.Sep24WithdrawCommand
	transactionPrincipal usecase.OrderPrincipal
	transactionID        string
	depositView          usecase.Sep24TransactionView
	withdrawView         usecase.Sep24TransactionView
	transactionView      usecase.Sep24TransactionView
	transactionViews     []usecase.Sep24TransactionView
	depositErr           error
	withdrawErr          error
	transactionErr       error
}

func (f *sep24HandlerServiceFake) StartDeposit(_ context.Context, command usecase.Sep24DepositCommand) (usecase.Sep24TransactionView, error) {
	f.depositCommand = command
	return f.depositView, f.depositErr
}

func (f *sep24HandlerServiceFake) StartWithdraw(_ context.Context, command usecase.Sep24WithdrawCommand) (usecase.Sep24TransactionView, error) {
	f.withdrawCommand = command
	return f.withdrawView, f.withdrawErr
}

func (f *sep24HandlerServiceFake) GetTransaction(_ context.Context, principal usecase.OrderPrincipal, transactionID string) (usecase.Sep24TransactionView, error) {
	f.transactionPrincipal = principal
	f.transactionID = transactionID
	return f.transactionView, f.transactionErr
}

func (f *sep24HandlerServiceFake) ListTransactions(_ context.Context, _ usecase.OrderPrincipal, _ int) ([]usecase.Sep24TransactionView, error) {
	return f.transactionViews, nil
}

type sep24HandlerAPIAuthenticatorFake struct {
	principal usecase.Principal
}

func TestStellarTomlAdvertisesSEP10WithoutSEP45(t *testing.T) {
	gin.SetMode(gin.TestMode)
	handler := NewSep24Handler(nil, Sep24Config{
		NetworkPassphrase: "Test SDF Network ; September 2015",
		DepositAccount:    "G" + strings.Repeat("A", 55),
		WebAuthEndpoint:   "https://anchor.example/auth",
		SigningKey:        "G" + strings.Repeat("B", 55),
	}, nil)
	router := gin.New()
	router.GET("/.well-known/stellar.toml", handler.StellarToml)

	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/.well-known/stellar.toml", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %q", response.Code, response.Body.String())
	}
	for _, expected := range []string{
		`WEB_AUTH_ENDPOINT = "https://anchor.example/auth"`,
		`SIGNING_KEY = "G` + strings.Repeat("B", 55) + `"`,
	} {
		if !strings.Contains(response.Body.String(), expected) {
			t.Errorf("stellar.toml missing %q: %s", expected, response.Body.String())
		}
	}
	if strings.Contains(response.Body.String(), "WEB_AUTH_FOR_CONTRACTS_ENDPOINT") {
		t.Fatal("stellar.toml must not advertise SEP-45")
	}
}

func (f sep24HandlerAPIAuthenticatorFake) Authenticate(context.Context, string) (usecase.Principal, error) {
	return f.principal, nil
}

func TestSEP24DepositRequiresAuthenticatedOrderPrincipal(t *testing.T) {
	gin.SetMode(gin.TestMode)
	service := &sep24HandlerServiceFake{}
	handler := NewSep24Handler(service, Sep24Config{TransferServerURL: "https://anchor.example/sep24"}, nil)
	router := gin.New()
	router.POST("/transactions/deposit/interactive", handler.Deposit)

	request := httptest.NewRequest(http.MethodPost, "/transactions/deposit/interactive", nil)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusUnauthorized)
	}
}

func TestSEP24InfoUsesExplicitAmountUnits(t *testing.T) {
	gin.SetMode(gin.TestMode)
	handler := NewSep24Handler(nil, Sep24Config{
		DepositMinAmountMinor: 10_000,
		DepositMaxAmountMinor: 10_000_000,
	}, nil)
	router := gin.New()
	router.GET("/sep24/info", handler.Info)

	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/sep24/info", nil))

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %q", response.Code, response.Body.String())
	}
	var payload struct {
		Deposit  map[string]map[string]any `json:"deposit"`
		Withdraw map[string]map[string]any `json:"withdraw"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decoding response: %v", err)
	}
	if payload.Deposit["KXLM"]["min_amount"] != "0.1" || payload.Deposit["KXLM"]["max_amount"] != "1000" ||
		payload.Deposit["KXLM"]["enabled"] != true {
		t.Fatalf("deposit info = %#v", payload.Deposit["KXLM"])
	}
	if _, legacy := payload.Deposit["KXLM"]["amount_unit"]; legacy {
		t.Fatalf("deposit info must not expose non-standard amount_unit: %#v", payload.Deposit["KXLM"])
	}
	if payload.Withdraw["KXLM"]["min_amount"] != "0.1" || payload.Withdraw["KXLM"]["max_amount"] != "1000" {
		t.Fatalf("withdraw info = %#v", payload.Withdraw["KXLM"])
	}
}

func TestSEP24DepositCreatesMappedInteractiveResponseFromMultipartForm(t *testing.T) {
	gin.SetMode(gin.TestMode)
	principal := usecase.Principal{ClientID: "client-1", OwnerUserID: "user-1"}
	service := &sep24HandlerServiceFake{depositView: usecase.Sep24TransactionView{
		ID: "deposit-order-1", Kind: usecase.Sep24KindDeposit, Status: "pending_user_transfer_start",
		Order: usecase.OrderView{Checkout: &usecase.Checkout{
			PaymentLinkURL: "https://checkout-staging.xendit.co/sessions/ps-1",
		}},
	}}
	handler := NewSep24Handler(service, Sep24Config{TransferServerURL: "https://anchor.example/sep24"}, nil)
	router := gin.New()
	router.Use(middleware.RequireOrderPrincipal(sep24HandlerAPIAuthenticatorFake{principal: principal}, nil, middleware.DefaultSessionCookieName, nil))
	router.POST("/transactions/deposit/interactive", handler.Deposit)

	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	for key, value := range map[string]string{
		"asset_code":   "KXLM",
		"amount_minor": "100000",
		"account":      "G" + strings.Repeat("A", 55),
		"memo":         "wallet-memo",
	} {
		if err := form.WriteField(key, value); err != nil {
			t.Fatalf("writing form field %q: %v", key, err)
		}
	}
	if err := form.Close(); err != nil {
		t.Fatalf("closing form: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost, "/transactions/deposit/interactive", &body)
	request.Header.Set("Authorization", "Bearer pk_test_secret")
	request.Header.Set("Content-Type", form.FormDataContentType())
	request.Header.Set("Idempotency-Key", "wallet-deposit-1")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %q", response.Code, response.Body.String())
	}
	if service.depositCommand.Principal.OwnerUserID != "user-1" || service.depositCommand.AmountMinor != entity.IDR(100_000) ||
		service.depositCommand.Destination != "G"+strings.Repeat("A", 55) || service.depositCommand.Memo != "wallet-memo" {
		t.Fatalf("deposit command = %+v", service.depositCommand)
	}
	var payload struct {
		Type           string `json:"type"`
		ID             string `json:"id"`
		URL            string `json:"url"`
		PaymentLinkURL string `json:"payment_link_url"`
		KYCRequired    bool   `json:"kyc_required"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decoding response: %v", err)
	}
	if payload.Type != "interactive_customer_info_needed" || payload.ID != "deposit-order-1" ||
		payload.URL != "https://anchor.example/sep24/interactive/deposit-order-1" ||
		payload.PaymentLinkURL != "https://checkout-staging.xendit.co/sessions/ps-1" || payload.KYCRequired {
		t.Fatalf("payload = %+v", payload)
	}
}

func TestSEP24TransactionUsesPersistedStatusInsteadOfClientSuppliedStatus(t *testing.T) {
	gin.SetMode(gin.TestMode)
	principal := usecase.Principal{ClientID: "client-1", OwnerUserID: "user-1"}
	service := &sep24HandlerServiceFake{transactionView: usecase.Sep24TransactionView{
		ID: "deposit-order-1", Kind: usecase.Sep24KindDeposit, Status: "pending_user_transfer_start",
		Order: usecase.OrderView{Checkout: &usecase.Checkout{
			PaymentLinkURL: "https://checkout-staging.xendit.co/sessions/ps-1",
		}},
	}}
	handler := NewSep24Handler(service, Sep24Config{TransferServerURL: "https://anchor.example/sep24"}, nil)
	router := gin.New()
	router.Use(middleware.RequireOrderPrincipal(sep24HandlerAPIAuthenticatorFake{principal: principal}, nil, middleware.DefaultSessionCookieName, nil))
	router.GET("/transaction", handler.Transaction)

	request := httptest.NewRequest(http.MethodGet, "/transaction?id=deposit-order-1&internal_status=completed", nil)
	request.Header.Set("Authorization", "Bearer pk_test_secret")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %q", response.Code, response.Body.String())
	}
	if service.transactionID != "deposit-order-1" || service.transactionPrincipal.OwnerUserID != "user-1" {
		t.Fatalf("lookup = %q/%+v", service.transactionID, service.transactionPrincipal)
	}
	var payload struct {
		Transaction struct {
			Status         string `json:"status"`
			PaymentLinkURL string `json:"payment_link_url"`
		} `json:"transaction"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decoding response: %v", err)
	}
	if payload.Transaction.Status != "pending_user_transfer_start" ||
		payload.Transaction.PaymentLinkURL != "https://checkout-staging.xendit.co/sessions/ps-1" {
		t.Fatalf("transaction = %+v", payload.Transaction)
	}
}

func TestSEP24TransactionsReturnsOwnerHistory(t *testing.T) {
	gin.SetMode(gin.TestMode)
	principal := usecase.Principal{ClientID: "client-1", OwnerUserID: "user-1"}
	service := &sep24HandlerServiceFake{transactionViews: []usecase.Sep24TransactionView{
		{ID: "deposit-order-1", Kind: usecase.Sep24KindDeposit, Status: "completed"},
	}}
	handler := NewSep24Handler(service, Sep24Config{TransferServerURL: "https://anchor.example/sep24"}, nil)
	router := gin.New()
	router.Use(middleware.RequireOrderPrincipal(sep24HandlerAPIAuthenticatorFake{principal: principal}, nil, middleware.DefaultSessionCookieName, nil))
	router.GET("/transactions", handler.Transactions)

	request := httptest.NewRequest(http.MethodGet, "/transactions?limit=10", nil)
	request.Header.Set("Authorization", "Bearer pk_test_secret")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %q", response.Code, response.Body.String())
	}
	var payload struct {
		Transactions []struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"transactions"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decoding response: %v", err)
	}
	if len(payload.Transactions) != 1 || payload.Transactions[0].ID != "deposit-order-1" || payload.Transactions[0].Status != "completed" {
		t.Fatalf("transactions = %+v", payload.Transactions)
	}
}

type sep24InteractiveFake struct {
	exchangedToken string
	linkCalls      int
	completeCalls  int
}

func (f *sep24InteractiveFake) Start(context.Context, usecase.SEP10Principal, usecase.Sep24InteractiveRequest) (usecase.Sep24InteractiveView, error) {
	return usecase.Sep24InteractiveView{}, nil
}

func (f *sep24InteractiveFake) Load(context.Context, usecase.SEP10Principal, string) (usecase.Sep24InteractiveView, error) {
	return usecase.Sep24InteractiveView{ID: "deposit-interactive-1", Kind: usecase.Sep24KindDeposit}, nil
}

func (f *sep24InteractiveFake) LoadBrowser(context.Context, string, string) (usecase.Sep24InteractiveView, error) {
	return usecase.Sep24InteractiveView{ID: "deposit-interactive-1", Kind: usecase.Sep24KindDeposit}, nil
}

func (f *sep24InteractiveFake) ExchangeBrowserToken(_ context.Context, transactionID, token string) (usecase.Sep24InteractiveView, string, error) {
	f.exchangedToken = token
	return usecase.Sep24InteractiveView{ID: transactionID, Kind: usecase.Sep24KindDeposit}, "cookie-token", nil
}

func (f *sep24InteractiveFake) Link(context.Context, string, usecase.AuthenticatedUser) (usecase.Sep24InteractiveView, error) {
	f.linkCalls++
	return usecase.Sep24InteractiveView{}, nil
}

func (f *sep24InteractiveFake) Complete(context.Context, string, usecase.AuthenticatedUser, usecase.Sep24InteractiveCompletion) (usecase.Sep24TransactionView, error) {
	f.completeCalls++
	return usecase.Sep24TransactionView{ID: "deposit-interactive-1", Kind: usecase.Sep24KindDeposit, Status: "pending_user_transfer_start"}, nil
}

func (f *sep24InteractiveFake) InteractiveCSRFToken(transactionID, token string) string {
	return "csrf-" + transactionID + "-" + token
}

func newInteractiveHandler(fake *sep24InteractiveFake) *Sep24Handler {
	handler := NewSep24Handler(nil, Sep24Config{
		TransferServerURL: "https://anchor.example/sep24",
		AllowedOrigins:    []string{"https://wallet.example"},
	}, nil)
	handler.ConfigureInteractive(fake, nil, nil, "")
	return handler
}

func TestSEP24InteractiveGETExchangesTokenWithoutMutating(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fake := &sep24InteractiveFake{}
	handler := newInteractiveHandler(fake)
	router := gin.New()
	router.GET("/sep24/interactive/:id", handler.Interactive)
	router.POST("/sep24/interactive/:id", handler.InteractiveComplete)

	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/sep24/interactive/deposit-interactive-1?token=url-token", nil))
	if response.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303 (body=%q)", response.Code, response.Body.String())
	}
	if response.Header().Get("Cache-Control") != "no-store" || response.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("missing no-store/no-referrer headers: %v", response.Header())
	}
	cookies := response.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].Path != "/sep24/interactive" {
		t.Fatalf("interactive cookie = %+v", cookies)
	}
	if cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatalf("cookie SameSite = %v", cookies[0].SameSite)
	}
	if fake.linkCalls != 0 || fake.completeCalls != 0 {
		t.Fatalf("GET mutated state: links=%d completes=%d", fake.linkCalls, fake.completeCalls)
	}

	// Following the redirect with the cookie renders a page carrying the
	// per-session CSRF token and still performs no mutation.
	page := httptest.NewRecorder()
	pageRequest := httptest.NewRequest(http.MethodGet, "/sep24/interactive/deposit-interactive-1", nil)
	pageRequest.AddCookie(cookies[0])
	router.ServeHTTP(page, pageRequest)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "csrf-deposit-interactive-1-cookie-token") {
		t.Fatalf("page status = %d, body = %q", page.Code, page.Body.String())
	}
	if fake.linkCalls != 0 || fake.completeCalls != 0 {
		t.Fatalf("page render mutated state: links=%d completes=%d", fake.linkCalls, fake.completeCalls)
	}
}

func TestSEP24InteractivePOSTRequiresCookieCSRFAndOrigin(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fake := &sep24InteractiveFake{}
	handler := newInteractiveHandler(fake)
	router := gin.New()
	router.POST("/sep24/interactive/:id", handler.InteractiveComplete)

	cookie := &http.Cookie{Name: "kailopay_sep24_session", Value: "cookie-token"}
	post := func(origin, csrf string) *httptest.ResponseRecorder {
		form := url.Values{"_csrf": {csrf}}
		request := httptest.NewRequest(http.MethodPost, "/sep24/interactive/deposit-interactive-1", strings.NewReader(form.Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if origin != "" {
			request.Header.Set("Origin", origin)
		}
		request.AddCookie(cookie)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		return response
	}

	if response := post("https://anchor.example", ""); response.Code != http.StatusForbidden {
		t.Fatalf("missing csrf status = %d, want 403", response.Code)
	}
	if response := post("https://evil.example", "csrf-deposit-interactive-1-cookie-token"); response.Code != http.StatusBadRequest {
		t.Fatalf("cross-origin status = %d, want 400", response.Code)
	}
	if fake.completeCalls != 0 {
		t.Fatalf("cross-site post completed a transfer: %d", fake.completeCalls)
	}
	// Without a signed-in user the valid request renders the sign-in page and
	// never completes; the origin and CSRF checks must already have passed.
	response := post("https://wallet.example", "csrf-deposit-interactive-1-cookie-token")
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "Sign in") {
		t.Fatalf("valid request status = %d, body = %q", response.Code, response.Body.String())
	}
	if fake.completeCalls != 0 {
		t.Fatalf("unauthenticated post completed a transfer: %d", fake.completeCalls)
	}
}

func TestSEP24DepositRejectsMismatchedAssetIssuer(t *testing.T) {
	gin.SetMode(gin.TestMode)
	principal := usecase.Principal{ClientID: "client-1", OwnerUserID: "user-1"}
	service := &sep24HandlerServiceFake{}
	handler := NewSep24Handler(service, Sep24Config{
		TransferServerURL: "https://anchor.example/sep24",
		AssetIssuer:       "G" + strings.Repeat("B", 55),
	}, nil)
	router := gin.New()
	router.Use(middleware.RequireOrderPrincipal(sep24HandlerAPIAuthenticatorFake{principal: principal}, nil, middleware.DefaultSessionCookieName, nil))
	router.POST("/transactions/deposit/interactive", handler.Deposit)

	form := url.Values{
		"asset_code":   {"KXLM"},
		"amount_minor": {"100000"},
		"asset_issuer": {"G" + strings.Repeat("C", 55)},
	}
	request := httptest.NewRequest(http.MethodPost, "/transactions/deposit/interactive", strings.NewReader(form.Encode()))
	request.Header.Set("Authorization", "Bearer pk_test_secret")
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	if response.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %q", response.Code, response.Body.String())
	}
	if service.depositCommand.Principal.OwnerUserID != "" {
		t.Fatal("mismatched issuer reached order creation")
	}
}

func TestSEP24InfoAdvertisesNativeXLMInNativeMode(t *testing.T) {
	gin.SetMode(gin.TestMode)
	handler := NewSep24Handler(nil, Sep24Config{
		DeliveryAssetCode:    "XLM",
		AssetClawbackEnabled: true,
	}, nil)
	router := gin.New()
	router.GET("/sep24/info", handler.Info)

	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/sep24/info", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %q", response.Code, response.Body.String())
	}
	var payload struct {
		Deposit  map[string]map[string]any `json:"deposit"`
		Withdraw map[string]map[string]any `json:"withdraw"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decoding info: %v", err)
	}
	xlm, ok := payload.Deposit["XLM"]
	if !ok {
		t.Fatalf("deposit assets = %+v, want XLM", payload.Deposit)
	}
	if xlm["min_amount"] != "0.1" || xlm["fee_fixed"] != float64(0) {
		t.Fatalf("XLM info = %+v", xlm)
	}
	if _, leaked := xlm["clawback_enabled"]; leaked {
		t.Fatal("native XLM info must not disclose clawback")
	}
	if _, ok := payload.Withdraw["KXLM"]; !ok {
		t.Fatalf("withdraw assets = %+v, want KXLM off-ramp", payload.Withdraw)
	}
}

func TestSEP24NativeProjectionShowsXLMWithoutRedemptionInternals(t *testing.T) {
	handler := NewSep24Handler(nil, Sep24Config{DeliveryAssetCode: "XLM", TransferServerURL: "https://anchor.example"}, nil)
	transaction := handler.publicTransaction(usecase.Sep24TransactionView{
		ID: "deposit-1", Kind: usecase.Sep24KindDeposit, Status: "pending_stellar",
		Order: usecase.OrderView{AssetCode: "XLM", AssetAmount: 40_000_000, FiatAmountMinor: 100_000},
	})
	if transaction["amount_out_asset"] != "XLM" {
		t.Fatalf("amount_out_asset = %v, want XLM", transaction["amount_out_asset"])
	}
	if _, leaked := transaction["amount_out_asset_issuer"]; leaked {
		t.Fatal("native projection must not expose an issuer")
	}
	for key := range transaction {
		if strings.Contains(key, "redemption") {
			t.Fatalf("projection leaked internal redemption field %q", key)
		}
	}
}
