package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/febry3/kailopay-be/internal/handler/middleware"
	"github.com/febry3/kailopay-be/internal/usecase"
	"github.com/gin-gonic/gin"
)

type Sep38Service interface {
	IndicativePrice(ctx context.Context, sellAsset, buyAsset string) (usecase.Sep38IndicativePrice, error)
	Price(ctx context.Context, request usecase.Sep38PriceRequest) (usecase.Sep38Price, error)
}

type Sep38Handler struct {
	service Sep38Service
	logger  *slog.Logger
	quotes  usecase.Sep38QuoteService
	sep10   middleware.SEP10Authenticator
}

func NewSep38Handler(service Sep38Service, logger *slog.Logger) *Sep38Handler {
	if logger == nil {
		logger = slog.Default()
	}
	return &Sep38Handler{service: service, logger: logger}
}

func (h *Sep38Handler) ConfigureFirmQuotes(service usecase.Sep38QuoteService, sep10 middleware.SEP10Authenticator) {
	h.quotes = service
	h.sep10 = sep10
}

func (h *Sep38Handler) CreateQuote(c *gin.Context) {
	principal, ok := middleware.SEP10Principal(c.Request.Context())
	if !ok || h.quotes == nil {
		c.AbortWithStatus(http.StatusUnauthorized)
		return
	}
	var request struct {
		SellAsset          string `json:"sell_asset"`
		BuyAsset           string `json:"buy_asset"`
		SellAmount         string `json:"sell_amount"`
		BuyAmount          string `json:"buy_amount"`
		SellDeliveryMethod string `json:"sell_delivery_method"`
		BuyDeliveryMethod  string `json:"buy_delivery_method"`
		Context            string `json:"context"`
	}
	if err := c.ShouldBindJSON(&request); err != nil {
		h.writeError(c, usecase.ErrInvalidSEP38Request)
		return
	}
	quote, err := h.quotes.Create(c.Request.Context(), principal, usecase.Sep38QuoteRequest{
		SellAsset: request.SellAsset, BuyAsset: request.BuyAsset, SellAmount: request.SellAmount,
		BuyAmount: request.BuyAmount, SellDeliveryMethod: request.SellDeliveryMethod,
		BuyDeliveryMethod: request.BuyDeliveryMethod, Context: request.Context,
	})
	if err != nil {
		h.writeQuoteError(c, err)
		return
	}
	h.writeQuoteStatus(c, http.StatusCreated, quote)
}

func (h *Sep38Handler) GetQuote(c *gin.Context) {
	principal, ok := middleware.SEP10Principal(c.Request.Context())
	if !ok || h.quotes == nil {
		c.AbortWithStatus(http.StatusUnauthorized)
		return
	}
	quote, err := h.quotes.Get(c.Request.Context(), principal, c.Param("id"))
	if err != nil {
		h.writeQuoteError(c, err)
		return
	}
	h.writeQuote(c, quote)
}

func (h *Sep38Handler) writeQuote(c *gin.Context, quote usecase.Sep38QuoteView) {
	h.writeQuoteStatus(c, http.StatusOK, quote)
}

func (h *Sep38Handler) writeQuoteStatus(c *gin.Context, status int, quote usecase.Sep38QuoteView) {
	response := gin.H{
		"id": quote.QuoteID, "quote_id": quote.QuoteID,
		"sell_asset": quote.SellAsset, "buy_asset": quote.BuyAsset,
		"sell_amount": quote.SellAmount, "buy_amount": quote.BuyAmount,
		"price": quote.Price, "total_price": quote.Price,
		"fee":        gin.H{"total": "0", "asset": quote.SellAsset},
		"spread_bps": quote.SpreadBPS, "expires_at": quote.ExpiresAt,
	}
	if quote.DeliveryMethod != "" {
		response["delivery_method"] = quote.DeliveryMethod
	}
	if quote.SellDeliveryMethod != "" {
		response["sell_delivery_method"] = quote.SellDeliveryMethod
	}
	if quote.BuyDeliveryMethod != "" {
		response["buy_delivery_method"] = quote.BuyDeliveryMethod
	}
	c.JSON(status, response)
}

func (h *Sep38Handler) writeQuoteError(c *gin.Context, err error) {
	status := http.StatusServiceUnavailable
	message := "The quote service is temporarily unavailable."
	switch {
	case errors.Is(err, usecase.ErrInvalidSEP38Request), errors.Is(err, usecase.ErrAmountOutOfRange):
		status, message = http.StatusBadRequest, "The SEP-38 request is invalid."
	case errors.Is(err, usecase.ErrSEP38QuoteNotFound):
		status, message = http.StatusNotFound, "The quote does not exist for this wallet."
	case errors.Is(err, usecase.ErrSEP38QuoteExpired):
		status, message = http.StatusGone, "The quote has expired."
	case errors.Is(err, usecase.ErrSEP38QuoteConsumed), errors.Is(err, usecase.ErrSEP38QuoteConflict):
		status, message = http.StatusConflict, "The quote cannot be used by this request."
	}
	if status == http.StatusServiceUnavailable {
		h.logger.ErrorContext(c.Request.Context(), "SEP-38 firm quote request failed", slog.Any("error", err))
	}
	c.JSON(status, gin.H{"error": message, "request_id": middleware.RequestIDFromContext(c)})
}

func (h *Sep38Handler) Info(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"assets": []gin.H{
			{"asset": h.assetIdentifier()},
			{
				"asset":                 usecase.Sep38IDRAsset,
				"sell_delivery_methods": sep38DeliveryMethods(usecase.Sep38IDRSellDeliveryMethods),
				"buy_delivery_methods":  sep38DeliveryMethods(usecase.Sep38IDRBuyDeliveryMethods),
				"country_codes":         []string{"ID"},
			},
		},
	})
}

func (h *Sep38Handler) Prices(c *gin.Context) {
	hasSellAsset := strings.TrimSpace(c.Query("sell_asset")) != ""
	hasBuyAsset := strings.TrimSpace(c.Query("buy_asset")) != ""
	sellAsset, buyAsset, ok := h.sep38PairFromQuery(c)
	if !ok {
		h.writeError(c, usecase.ErrInvalidSEP38Request)
		return
	}
	price, err := h.service.IndicativePrice(c.Request.Context(), sellAsset, buyAsset)
	if err != nil {
		h.writeError(c, err)
		return
	}
	if hasBuyAsset && !hasSellAsset {
		asset := gin.H{"asset": price.SellAsset, "price": price.Price, "decimals": price.SellDecimals}
		c.JSON(http.StatusOK, gin.H{"sell_assets": []gin.H{asset}})
		return
	}
	asset := gin.H{"asset": price.BuyAsset, "price": price.Price, "decimals": price.BuyDecimals}
	c.JSON(http.StatusOK, gin.H{"buy_assets": []gin.H{asset}})
}

func (h *Sep38Handler) Price(c *gin.Context) {
	contextValue := strings.TrimSpace(c.Query("context"))
	if contextValue != "" && !usecase.ValidSEP38Context(contextValue) {
		h.writeError(c, usecase.ErrInvalidSEP38Request)
		return
	}
	sellMethod := strings.TrimSpace(c.Query("sell_delivery_method"))
	buyMethod := strings.TrimSpace(c.Query("buy_delivery_method"))
	if sellMethod != "" && !usecase.ValidSEP38DeliveryMethod(usecase.Sep38IDRAsset, sellMethod) {
		h.writeError(c, usecase.ErrInvalidSEP38Request)
		return
	}
	if buyMethod != "" && !usecase.ValidSEP38DeliveryMethod(usecase.Sep38IDRAsset, buyMethod) {
		h.writeError(c, usecase.ErrInvalidSEP38Request)
		return
	}
	request := usecase.Sep38PriceRequest{
		SellAsset:  c.Query("sell_asset"),
		BuyAsset:   c.Query("buy_asset"),
		SellAmount: c.Query("sell_amount"),
		BuyAmount:  c.Query("buy_amount"),
	}
	price, err := h.service.Price(c.Request.Context(), request)
	if err != nil {
		h.writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"total_price": price.TotalPrice,
		"price":       price.Price,
		"sell_asset":  price.SellAsset,
		"sell_amount": price.SellAmount,
		"buy_asset":   price.BuyAsset,
		"buy_amount":  price.BuyAmount,
		"fee":         gin.H{"total": "0", "asset": price.SellAsset},
	})
}

func sep38DeliveryMethods(names []string) []gin.H {
	descriptions := map[string]string{
		"xendit":                "Pay IDR using the hosted sandbox checkout.",
		"qris":                  "Pay IDR using QRIS in the hosted sandbox checkout.",
		"bri_va":                "Pay IDR using a BRI virtual account in the hosted sandbox checkout.",
		"sandbox_bank_transfer": "Receive IDR through the sandbox payout simulation.",
	}
	methods := make([]gin.H, 0, len(names))
	for _, name := range names {
		methods = append(methods, gin.H{"name": name, "description": descriptions[name]})
	}
	return methods
}

func (h *Sep38Handler) sep38PairFromQuery(c *gin.Context) (string, string, bool) {
	sellAsset := strings.TrimSpace(c.Query("sell_asset"))
	buyAsset := strings.TrimSpace(c.Query("buy_asset"))
	assetID := h.assetIdentifier()
	switch {
	case sellAsset == usecase.Sep38IDRAsset && buyAsset == "":
		buyAsset = assetID
	case sellAsset == assetID && buyAsset == "":
		buyAsset = usecase.Sep38IDRAsset
	case sellAsset == "" && buyAsset == assetID:
		sellAsset = usecase.Sep38IDRAsset
	case sellAsset == "" && buyAsset == usecase.Sep38IDRAsset:
		sellAsset = assetID
	}
	return sellAsset, buyAsset, sellAsset != "" && buyAsset != ""
}

func (h *Sep38Handler) assetIdentifier() string {
	if identified, ok := h.service.(interface{ AssetIdentifier() string }); ok {
		return identified.AssetIdentifier()
	}
	return usecase.Sep38XLMAsset
}

func (h *Sep38Handler) writeError(c *gin.Context, err error) {
	status := http.StatusServiceUnavailable
	message := "The quote service is temporarily unavailable."
	if errors.Is(err, usecase.ErrInvalidSEP38Request) || errors.Is(err, usecase.ErrAmountOutOfRange) {
		status = http.StatusBadRequest
		message = "The SEP-38 request is invalid."
	}
	if errors.Is(err, usecase.ErrInvalidPrice) || errors.Is(err, usecase.ErrStalePrice) {
		message = "A fresh indicative price is unavailable."
	}
	if status == http.StatusServiceUnavailable {
		h.logger.ErrorContext(c.Request.Context(), "SEP-38 request failed", slog.Any("error", err))
	}
	c.JSON(status, gin.H{"error": message, "request_id": middleware.RequestIDFromContext(c)})
}
