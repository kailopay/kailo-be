package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/febry3/kailopay-be/internal/entity"
	"github.com/febry3/kailopay-be/internal/platform"
	"github.com/febry3/kailopay-be/internal/usecase"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const onrampCreateOperation = "onramp.create"

const webhookDeliveryTopic = "webhook.deliver"

// Network fee reserve for a single Stellar operation. Native-XLM delivery
// reserves the delivered amount plus this buffer; KXLM delivery reserves only
// the buffer because the asset is issued by the treasury.
const stellarFeeReserve entity.Stroops = 10_000

type OnrampRepository struct {
	db                *gorm.DB
	tx                txManager
	treasuryAccount   string
	redemptionAccount string
	reserveAccount    string
	network           string
	operatingBuffer   entity.Stroops
}

func NewOnrampRepository(db *gorm.DB, treasuryAccount, redemptionAccount, reserveAccount, network string, operatingBuffer entity.Stroops) *OnrampRepository {
	return &OnrampRepository{db: db, tx: newTxManager(db), treasuryAccount: treasuryAccount,
		redemptionAccount: redemptionAccount, reserveAccount: reserveAccount, network: network, operatingBuffer: operatingBuffer}
}

func (r *OnrampRepository) FindReplay(ctx context.Context, principal usecase.OrderPrincipal, keyHash, requestHash string) (usecase.OrderView, bool, error) {
	var record entity.IdempotencyRecord
	query, err := applyIdempotencyOwnership(r.db.WithContext(ctx), principal)
	if err != nil {
		return usecase.OrderView{}, false, err
	}
	err = query.Where("operation = ? AND key_hash = ?", onrampCreateOperation, keyHash).First(&record).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return usecase.OrderView{}, false, nil
	}
	if err != nil {
		return usecase.OrderView{}, false, fmt.Errorf("finding idempotency record: %w", err)
	}
	if record.RequestHash != requestHash {
		return usecase.OrderView{}, false, usecase.ErrIdempotencyConflict
	}
	if record.CreatedResourceID == nil {
		if record.State == "processing" {
			return usecase.OrderView{}, true, usecase.ErrIdempotencyInFlight
		}
		return usecase.OrderView{}, false, fmt.Errorf("idempotency record has no order: %w", usecase.ErrCheckoutUnknown)
	}
	view, err := r.Get(ctx, principal, *record.CreatedResourceID)
	if err != nil {
		return usecase.OrderView{}, false, err
	}
	if record.State == "processing" && view.Checkout == nil && view.Status == entity.OrderStatusCreated {
		return view, true, usecase.ErrIdempotencyInFlight
	}
	return view, true, nil
}

func (r *OnrampRepository) ReserveAndCreate(ctx context.Context, record usecase.CreateRecord, observedBalance entity.Stroops) error {
	ownership, err := orderOwnershipFor(record.Principal)
	if err != nil {
		return err
	}
	return r.tx.do(ctx, func(tx *gorm.DB) error {
		if err := validateRetailSessionOwnership(ctx, tx, record.Principal); err != nil {
			return err
		}
		treasury, err := r.lockTreasury(ctx, tx, observedBalance, record.CreatedAt)
		if err != nil {
			return err
		}
		if err := seedReserveLedger(tx, treasury, record.CreatedAt); err != nil {
			return err
		}
		position, err := reservePositionFor(tx, treasury.ID)
		if err != nil {
			return err
		}
		assetCode := strings.TrimSpace(record.AssetCode)
		if assetCode == "" {
			assetCode = usecase.KXLMAssetCode
		}
		assetIssuer := strings.TrimSpace(record.AssetIssuer)
		reservationAmount := stellarFeeReserve
		requiredReserve := int64(reservationAmount)
		if assetCode == usecase.NativeXLMAssetCode {
			reservationAmount = record.Quote.AssetAmount + stellarFeeReserve
			requiredReserve = int64(reservationAmount)
			assetIssuer = ""
		} else {
			if assetIssuer == "" {
				assetIssuer = r.treasuryAccount
			}
			// KXLM issuance creates a one-for-one redeemable obligation that
			// must stay covered by the native reserve.
			requiredReserve += int64(record.Quote.AssetAmount)
		}
		redemptionAccount := strings.TrimSpace(record.RedemptionAccount)
		reserveAccount := strings.TrimSpace(record.ReserveAccount)
		if assetCode == usecase.NativeXLMAssetCode {
			if redemptionAccount == "" {
				redemptionAccount = r.redemptionAccount
			}
			if reserveAccount == "" {
				reserveAccount = r.reserveAccount
			}
			if reserveAccount == "" {
				reserveAccount = r.treasuryAccount
			}
		}
		available := entity.Stroops(treasury.ObservedBalanceStroops - treasury.ReservedStroops - treasury.OperatingBufferStroops)
		if available < reservationAmount {
			return usecase.ErrInsufficientLiquidity
		}
		coverage := position.Balance - position.Pending - position.Outstanding
		if coverage < requiredReserve {
			return usecase.ErrInsufficientLiquidity
		}

		order := entity.OrderRecord{
			ID: record.OrderID, ClientID: ownership.ClientID, CreatedByUserID: ownership.CreatedByUserID,
			RetailSessionID: ownership.RetailSessionID, WalletAccount: strPtrIfNotEmpty(record.WalletAccount), QuoteID: strPtrIfNotEmpty(record.QuoteID),
			Direction: "onramp", Status: string(entity.OrderStatusCreated), Version: 1,
			Currency: "IDR", FiatAmountMinor: int64(record.Quote.FiatAmount), AssetCode: assetCode, AssetIssuer: assetIssuer,
			Network: r.network, AssetAmount: record.Quote.AssetAmount.String(), AssetAmountStroops: int64(record.Quote.AssetAmount),
			QuoteProvider: "coinmarketcap", QuoteSourceAt: record.Quote.SourceAt, QuoteRate: record.Quote.Rate,
			QuoteAdjustedRate: record.Quote.AdjustedRate, QuoteSpreadBPS: record.Quote.SpreadBPS, QuoteExpiresAt: record.Quote.ExpiresAt,
			PaymentMethod: strPtr(string(record.PaymentMethod)), GatewayProvider: strPtr("xendit"), StellarSource: &r.treasuryAccount,
			StellarDestination: &record.Destination, DeliveryRedemptionAccount: redemptionAccount,
			DeliveryReserveAccount: reserveAccount, CreatedAt: record.CreatedAt, UpdatedAt: record.CreatedAt,
		}
		if record.Memo != "" {
			order.StellarMemo = &record.Memo
		}
		if err := tx.Create(&order).Error; err != nil {
			return fmt.Errorf("creating order: %w", err)
		}
		if err := createSandboxOrderFinancial(tx, order); err != nil {
			return err
		}
		if record.QuoteID != "" {
			if err := consumeSEP38Quote(tx, record.WalletAccount, record.QuoteID, record.CreatedAt); err != nil {
				return err
			}
		}
		reservationID, err := platform.NewID()
		if err != nil {
			return err
		}
		reservation := entity.TreasuryReservation{ID: reservationID, TreasuryID: treasury.ID, OrderID: order.ID,
			AmountStroops: int64(reservationAmount), Status: "reserved", ExpiresAt: record.Quote.ExpiresAt,
			CreatedAt: record.CreatedAt, UpdatedAt: record.CreatedAt}
		if err := tx.Create(&reservation).Error; err != nil {
			return fmt.Errorf("creating treasury reservation: %w", err)
		}
		if err := tx.Model(&entity.TreasuryAccount{}).Where("id = ?", treasury.ID).
			Update("reserved_stroops", gorm.Expr("reserved_stroops + ?", reservationAmount)).Error; err != nil {
			return fmt.Errorf("reserving treasury balance: %w", err)
		}
		orderID := order.ID
		entry := reserveEntry{TreasuryID: treasury.ID, OrderID: &orderID, Reference: "onramp.create:" + order.ID, Now: record.CreatedAt,
			Metadata: map[string]string{"asset_code": assetCode}}
		if assetCode == usecase.NativeXLMAssetCode {
			entry.EntryType = entity.ReserveEntryPendingDelivery
			entry.Amount = int64(reservationAmount)
			entry.Metadata["reservation_stroops"] = fmt.Sprintf("%d", reservationAmount)
		} else {
			entry.EntryType = entity.ReserveEntryObligation
			entry.Amount = int64(record.Quote.AssetAmount)
			entry.Metadata["reservation_stroops"] = fmt.Sprintf("%d", reservationAmount)
		}
		if err := appendReserveEntry(tx, entry); err != nil {
			return err
		}
		if err := appendOrderEvent(tx, order.ID, 1, "order.created", "", string(entity.OrderStatusCreated), record.CreatedAt); err != nil {
			return err
		}
		idempotencyID, err := platform.NewID()
		if err != nil {
			return err
		}
		idempotency := entity.IdempotencyRecord{ID: idempotencyID, ClientID: ownership.ClientID, RetailUserID: ownership.RetailUserID, Operation: onrampCreateOperation,
			KeyHash: record.IdempotencyKeyHash, RequestHash: record.RequestHash, CreatedResourceID: &order.ID,
			State: "processing", ExpiresAt: record.CreatedAt.Add(24 * time.Hour), CreatedAt: record.CreatedAt, UpdatedAt: record.CreatedAt}
		if err := tx.Create(&idempotency).Error; err != nil {
			return fmt.Errorf("creating idempotency record: %w", err)
		}
		return nil
	})
}

func (r *OnrampRepository) AttachCheckout(ctx context.Context, orderID string, checkout usecase.Checkout) (usecase.OrderView, error) {
	err := r.tx.do(ctx, func(tx *gorm.DB) error {
		var order entity.OrderRecord
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", orderID).First(&order).Error; err != nil {
			return fmt.Errorf("locking order: %w", err)
		}
		if order.Status != string(entity.OrderStatusCreated) {
			return entity.ErrInvalidOrderState
		}
		now := time.Now().UTC()
		checkoutID, err := platform.NewID()
		if err != nil {
			return err
		}
		meta := map[string]string{"presentation_type": checkout.PresentationType, "presentation_value": checkout.PresentationValue,
			"payment_link_url": checkout.PaymentLinkURL}
		if strings.TrimSpace(checkout.ChannelCode) != "" {
			meta["provider_channel_code"] = checkout.ChannelCode
		}
		metadata, _ := json.Marshal(meta)
		presentation := checkout.PresentationValue
		var paymentRequestID *string
		if checkout.PaymentRequestID != "" {
			paymentRequestID = &checkout.PaymentRequestID
		}
		row := entity.PaymentCheckout{ID: checkoutID, OrderID: orderID, Provider: "xendit", ProviderCheckoutID: checkout.ProviderID,
			ProviderPaymentRequestID: paymentRequestID, Method: string(checkout.Method), Currency: "IDR", AmountMinor: order.FiatAmountMinor, Status: checkout.Status,
			PresentationReference: &presentation, ExpiresAt: checkout.ExpiresAt, Metadata: metadata, CreatedAt: now, UpdatedAt: now}
		if err := tx.Create(&row).Error; err != nil {
			return fmt.Errorf("creating payment checkout: %w", err)
		}
		if err := tx.Model(&entity.OrderRecord{}).Where("id = ? AND version = ?", order.ID, order.Version).
			Updates(map[string]any{"status": entity.OrderStatusPaymentPending, "version": order.Version + 1, "updated_at": now}).Error; err != nil {
			return fmt.Errorf("moving order to payment pending: %w", err)
		}
		if err := appendOrderEvent(tx, order.ID, order.Version+1, "checkout.created", order.Status, string(entity.OrderStatusPaymentPending), now); err != nil {
			return err
		}
		return tx.Model(&entity.IdempotencyRecord{}).Where("created_resource_id = ? AND operation = ?", order.ID, onrampCreateOperation).
			Updates(map[string]any{"state": "completed", "response_status": 201, "updated_at": now}).Error
	})
	if err != nil {
		return usecase.OrderView{}, err
	}
	var order entity.OrderRecord
	if err := r.db.WithContext(ctx).Where("id = ?", orderID).First(&order).Error; err != nil {
		return usecase.OrderView{}, err
	}
	return r.orderView(ctx, order)
}

func (r *OnrampRepository) FailCheckout(ctx context.Context, orderID, reason string) error {
	return r.releaseFailedOrder(ctx, orderID, entity.OrderStatusPaymentFailed, "checkout_failed", reason)
}

func (r *OnrampRepository) MarkCheckoutUnknown(ctx context.Context, orderID, reason string) error {
	return r.db.WithContext(ctx).Model(&entity.OrderRecord{}).Where("id = ? AND status = ?", orderID, entity.OrderStatusCreated).
		Updates(map[string]any{"failure_code": "checkout_unknown", "failure_stage": "payment", "failure_retryable": true, "updated_at": time.Now().UTC()}).Error
}

func (r *OnrampRepository) RecordCallbackReceipt(ctx context.Context, receipt usecase.CallbackReceipt) (bool, error) {
	var existing entity.GatewayEvent
	err := r.db.WithContext(ctx).Where("provider = ? AND provider_event_id = ?", "xendit", receipt.EventID).First(&existing).Error
	if err == nil {
		if existing.PayloadHash != receipt.PayloadHash {
			return false, usecase.ErrPaymentMismatch
		}
		return existing.ProcessedAt != nil, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return false, fmt.Errorf("finding callback receipt: %w", err)
	}
	id, err := platform.NewID()
	if err != nil {
		return false, err
	}
	providerReference := receipt.CheckoutID
	row := entity.GatewayEvent{ID: id, Provider: "xendit", ProviderEventID: receipt.EventID, EventType: receipt.EventType,
		CheckoutReference: &providerReference, PayloadHash: receipt.PayloadHash, SignatureVerified: true,
		MatchingResult: "pending", ReceivedAt: time.Now().UTC(), ProcessingStatus: "received"}
	result := r.db.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
	if result.Error != nil {
		return false, fmt.Errorf("creating callback receipt: %w", result.Error)
	}
	if result.RowsAffected > 0 {
		return false, nil
	}
	if err := r.db.WithContext(ctx).Where("provider = ? AND provider_event_id = ?", "xendit", receipt.EventID).First(&existing).Error; err != nil {
		return false, fmt.Errorf("finding concurrent callback receipt: %w", err)
	}
	if existing.PayloadHash != receipt.PayloadHash {
		return false, usecase.ErrPaymentMismatch
	}
	return existing.ProcessedAt != nil, nil
}

func (r *OnrampRepository) ListCheckoutUnknown(ctx context.Context, limit int) ([]usecase.CheckoutReconcileCandidate, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	var orders []entity.OrderRecord
	if err := r.db.WithContext(ctx).
		Where("failure_code = ? AND status = ?", "checkout_unknown", entity.OrderStatusCreated).
		Order("created_at ASC").Limit(limit).Find(&orders).Error; err != nil {
		return nil, fmt.Errorf("listing checkout_unknown orders: %w", err)
	}
	candidates := make([]usecase.CheckoutReconcileCandidate, 0, len(orders))
	for _, order := range orders {
		candidate := usecase.CheckoutReconcileCandidate{OrderID: order.ID}
		var checkout entity.PaymentCheckout
		if err := r.db.WithContext(ctx).Where("order_id = ? AND provider = ?", order.ID, "xendit").First(&checkout).Error; err == nil {
			candidate.ProviderCheckoutID = checkout.ProviderCheckoutID
			if checkout.ProviderPaymentRequestID != nil {
				candidate.ProviderPaymentRequestID = *checkout.ProviderPaymentRequestID
			}
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, fmt.Errorf("loading checkout for reconciliation: %w", err)
		}
		candidates = append(candidates, candidate)
	}
	return candidates, nil
}

// ExpectedPaymentForOrder rebuilds payment expectations from the order alone,
// which is what an unknown checkout outcome has: no checkout row exists.
func (r *OnrampRepository) ExpectedPaymentForOrder(ctx context.Context, orderID string) (usecase.ExpectedPayment, error) {
	var order entity.OrderRecord
	if err := r.db.WithContext(ctx).Where("id = ?", orderID).First(&order).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return usecase.ExpectedPayment{}, usecase.ErrOrderNotFound
		}
		return usecase.ExpectedPayment{}, fmt.Errorf("finding reconciliation order: %w", err)
	}
	return usecase.ExpectedPayment{OrderID: order.ID, Amount: entity.IDR(order.FiatAmountMinor),
		Currency: order.Currency, AssetAmount: entity.Stroops(order.AssetAmountStroops)}, nil
}

func (r *OnrampRepository) ExpectedPayment(ctx context.Context, providerID string) (usecase.ExpectedPayment, error) {
	var checkout entity.PaymentCheckout
	if err := r.db.WithContext(ctx).Where("provider = ? AND (provider_checkout_id = ? OR provider_payment_request_id = ?)", "xendit", providerID, providerID).First(&checkout).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return usecase.ExpectedPayment{}, usecase.ErrOrderNotFound
		}
		return usecase.ExpectedPayment{}, fmt.Errorf("finding expected checkout: %w", err)
	}
	var order entity.OrderRecord
	if err := r.db.WithContext(ctx).Where("id = ?", checkout.OrderID).First(&order).Error; err != nil {
		return usecase.ExpectedPayment{}, fmt.Errorf("finding expected order: %w", err)
	}
	channel := "QRIS"
	if checkout.Method == string(usecase.PaymentMethodBRIVA) {
		channel = "BRI_VIRTUAL_ACCOUNT"
	}
	if checkout.Method == string(usecase.PaymentMethodXendit) {
		channel = ""
	}
	if len(checkout.Metadata) > 0 {
		var meta map[string]string
		if err := json.Unmarshal(checkout.Metadata, &meta); err == nil {
			if v := strings.TrimSpace(meta["provider_channel_code"]); v != "" {
				channel = v
			}
		}
	}
	return usecase.ExpectedPayment{OrderID: order.ID, ProviderID: providerID, Amount: entity.IDR(checkout.AmountMinor),
		Currency: checkout.Currency, Channel: channel, AssetAmount: entity.Stroops(order.AssetAmountStroops)}, nil
}

func (r *OnrampRepository) ConfirmPaymentAndEnqueue(ctx context.Context, confirmation usecase.PaymentConfirmation) error {
	return r.tx.do(ctx, func(tx *gorm.DB) error {
		var order entity.OrderRecord
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", confirmation.Expected.OrderID).First(&order).Error; err != nil {
			return fmt.Errorf("locking paid order: %w", err)
		}
		if order.Status == string(entity.OrderStatusStellarProcessing) || order.Status == string(entity.OrderStatusCompleted) {
			return nil
		}
		if order.Status == string(entity.OrderStatusExpired) || order.Status == string(entity.OrderStatusPaymentFailed) {
			// Late/expired payment: record for reconciliation and ack without retry storm.
			now := time.Now().UTC()
			_ = tx.Model(&entity.GatewayEvent{}).Where("provider = ? AND provider_event_id = ?", "xendit", confirmation.EventID).
				Updates(map[string]any{"order_reference": order.ID, "matching_result": "late_payment_expired", "processing_status": "processed", "processed_at": now}).Error
			return nil
		}
		if order.Status == string(entity.OrderStatusCreated) && order.FailureCode != nil && *order.FailureCode == "checkout_unknown" {
			if err := recoverUnknownCheckout(tx, &order, confirmation); err != nil {
				return err
			}
		}
		if order.Status != string(entity.OrderStatusPaymentPending) {
			return entity.ErrInvalidOrderState
		}
		now := time.Now().UTC()
		confirmUpdates := map[string]any{
			"status": entity.OrderStatusStellarProcessing, "version": order.Version + 2, "updated_at": now,
			"failure_code": nil, "failure_stage": nil, "failure_retryable": nil,
		}
		if err := tx.Model(&entity.OrderRecord{}).Where("id = ? AND version = ?", order.ID, order.Version).Updates(confirmUpdates).Error; err != nil {
			return fmt.Errorf("moving paid order to settlement: %w", err)
		}
		if err := appendOrderEvent(tx, order.ID, order.Version+1, "payment.confirmed", order.Status, string(entity.OrderStatusPaymentConfirmed), now); err != nil {
			return err
		}
		if err := appendOrderEvent(tx, order.ID, order.Version+2, "stellar.transfer_requested", string(entity.OrderStatusPaymentConfirmed), string(entity.OrderStatusStellarProcessing), now); err != nil {
			return err
		}
		intentRowID, err := platform.NewID()
		if err != nil {
			return err
		}
		intentID := "stellar-onramp-" + order.ID
		stellar := entity.StellarTransaction{ID: intentRowID, OrderID: order.ID, IntentID: intentID, Purpose: "transfer", Network: order.Network,
			AssetCode: order.AssetCode, AssetIssuer: order.AssetIssuer, Amount: order.AssetAmount, Source: order.StellarSource, Destination: order.StellarDestination,
			RedemptionAccount: strPtrIfNotEmpty(order.DeliveryRedemptionAccount), ReserveAccount: strPtrIfNotEmpty(order.DeliveryReserveAccount),
			Memo: order.StellarMemo, Status: "pending", CreatedAt: now, UpdatedAt: now}
		if err := tx.Create(&stellar).Error; err != nil {
			return fmt.Errorf("creating settlement intent: %w", err)
		}
		outboxID, err := platform.NewID()
		if err != nil {
			return err
		}
		payload, _ := json.Marshal(map[string]string{"order_id": order.ID, "intent_id": intentID})
		outbox := entity.OutboxMessage{ID: outboxID, Topic: "stellar.settle_onramp", AggregateType: "order", AggregateID: order.ID,
			Payload: payload, CreatedAt: now, AvailableAt: now}
		if err := tx.Create(&outbox).Error; err != nil {
			return fmt.Errorf("creating settlement outbox message: %w", err)
		}
		return tx.Model(&entity.GatewayEvent{}).Where("provider = ? AND provider_event_id = ?", "xendit", confirmation.EventID).
			Updates(map[string]any{"order_reference": order.ID, "matching_result": "matched", "processing_status": "processing"}).Error
	})
}

// recoverUnknownCheckout backfills a missing checkout row and moves a
// checkout_unknown order onto the confirmable payment_pending state.
func recoverUnknownCheckout(tx *gorm.DB, order *entity.OrderRecord, confirmation usecase.PaymentConfirmation) error {
	providerID := strings.TrimSpace(confirmation.Actual.ProviderID)
	if providerID == "" {
		providerID = strings.TrimSpace(confirmation.Expected.ProviderID)
	}
	if providerID == "" {
		return errors.New("verified checkout provider id is required")
	}
	now := time.Now().UTC()
	var checkout entity.PaymentCheckout
	err := tx.Where("order_id = ? AND provider = ?", order.ID, "xendit").First(&checkout).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		checkoutID, idErr := platform.NewID()
		if idErr != nil {
			return idErr
		}
		method := string(entity.PaymentMethodXendit)
		if order.PaymentMethod != nil && strings.TrimSpace(*order.PaymentMethod) != "" {
			method = *order.PaymentMethod
		}
		row := entity.PaymentCheckout{
			ID: checkoutID, OrderID: order.ID, Provider: "xendit", ProviderCheckoutID: providerID,
			Method: method, Currency: order.Currency, AmountMinor: order.FiatAmountMinor, Status: "COMPLETED",
			ExpiresAt: order.ExpiresAt, CreatedAt: now, UpdatedAt: now,
		}
		if err := tx.Create(&row).Error; err != nil {
			return fmt.Errorf("backfilling recovered checkout: %w", err)
		}
	} else if err != nil {
		return fmt.Errorf("loading recovered checkout: %w", err)
	}
	if err := tx.Model(&entity.OrderRecord{}).Where("id = ? AND version = ?", order.ID, order.Version).Updates(map[string]any{
		"status": entity.OrderStatusPaymentPending, "version": order.Version + 1, "updated_at": now,
		"failure_code": nil, "failure_stage": nil, "failure_retryable": nil,
	}).Error; err != nil {
		return fmt.Errorf("moving recovered checkout to payment pending: %w", err)
	}
	if err := appendOrderEvent(tx, order.ID, order.Version+1, "checkout.recovered", order.Status, string(entity.OrderStatusPaymentPending), now); err != nil {
		return err
	}
	order.Status = string(entity.OrderStatusPaymentPending)
	order.Version++
	order.FailureCode = nil
	return nil
}

func (r *OnrampRepository) CompleteCallback(ctx context.Context, eventID, result string) error {
	now := time.Now().UTC()
	status := "processed"
	if result != "processed" {
		status = "rejected"
	}
	return r.db.WithContext(ctx).Model(&entity.GatewayEvent{}).
		Where("provider = ? AND provider_event_id = ? AND processed_at IS NULL", "xendit", eventID).
		Updates(map[string]any{"matching_result": result, "processing_status": status, "processed_at": now}).Error
}

func (r *OnrampRepository) Get(ctx context.Context, principal usecase.OrderPrincipal, orderID string) (usecase.OrderView, error) {
	var order entity.OrderRecord
	query, err := applyOrderOwnership(r.db.WithContext(ctx).Where("id = ?", orderID), principal)
	if err != nil {
		return usecase.OrderView{}, err
	}
	if err := query.First(&order).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return usecase.OrderView{}, usecase.ErrOrderNotFound
		}
		return usecase.OrderView{}, fmt.Errorf("finding order: %w", err)
	}
	return r.orderView(ctx, order)
}

func (r *OnrampRepository) List(ctx context.Context, principal usecase.OrderPrincipal, limit int, cursor string) ([]usecase.OrderView, string, error) {
	query, err := applyOrderOwnership(r.db.WithContext(ctx), principal)
	if err != nil {
		return nil, "", err
	}
	query = query.Order("created_at DESC, id DESC").Limit(limit + 1)
	if cursor != "" {
		var cursorOrder entity.OrderRecord
		cursorQuery, err := applyOrderOwnership(r.db.WithContext(ctx).Select("created_at", "id").Where("id = ?", cursor), principal)
		if err != nil {
			return nil, "", err
		}
		if err := cursorQuery.First(&cursorOrder).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil, "", usecase.ErrOrderNotFound
			}
			return nil, "", usecase.ErrOrderNotFound
		}
		query = query.Where("(created_at, id) < (?, ?)", cursorOrder.CreatedAt, cursorOrder.ID)
	}
	rows := make([]entity.OrderRecord, 0, limit+1)
	if err := query.Find(&rows).Error; err != nil {
		return nil, "", fmt.Errorf("listing orders: %w", err)
	}
	next := ""
	if len(rows) > limit {
		next = rows[limit-1].ID
		rows = rows[:limit]
	}
	views := make([]usecase.OrderView, 0, len(rows))
	for _, row := range rows {
		view, err := r.orderView(ctx, row)
		if err != nil {
			return nil, "", err
		}
		views = append(views, view)
	}
	return views, next, nil
}

func (r *OnrampRepository) lockTreasury(ctx context.Context, tx *gorm.DB, observed entity.Stroops, now time.Time) (entity.TreasuryAccount, error) {
	var treasury entity.TreasuryAccount
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("network = ? AND public_account = ?", r.network, r.treasuryAccount).First(&treasury).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		id, idErr := platform.NewID()
		if idErr != nil {
			return entity.TreasuryAccount{}, idErr
		}
		treasury = entity.TreasuryAccount{ID: id, Network: r.network, PublicAccount: r.treasuryAccount,
			ObservedBalanceStroops: int64(observed), OperatingBufferStroops: int64(r.operatingBuffer), LastReconciledAt: now,
			CreatedAt: now, UpdatedAt: now}
		// Two first deliveries may race to create the treasury row. Let one win
		// and re-lock the winner instead of failing the whole transaction.
		result := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&treasury)
		if result.Error != nil {
			return entity.TreasuryAccount{}, fmt.Errorf("creating treasury account: %w", result.Error)
		}
		if result.RowsAffected == 0 {
			treasury = entity.TreasuryAccount{}
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("network = ? AND public_account = ?", r.network, r.treasuryAccount).First(&treasury).Error; err != nil {
				return entity.TreasuryAccount{}, fmt.Errorf("locking concurrently created treasury account: %w", err)
			}
			treasury.ObservedBalanceStroops = int64(observed)
			treasury.LastReconciledAt = now
			treasury.UpdatedAt = now
			if err := tx.Save(&treasury).Error; err != nil {
				return entity.TreasuryAccount{}, fmt.Errorf("reconciling treasury account: %w", err)
			}
		}
		return treasury, nil
	}
	if err != nil {
		return entity.TreasuryAccount{}, fmt.Errorf("locking treasury account: %w", err)
	}
	treasury.ObservedBalanceStroops = int64(observed)
	treasury.LastReconciledAt = now
	treasury.UpdatedAt = now
	if err := tx.Save(&treasury).Error; err != nil {
		return entity.TreasuryAccount{}, fmt.Errorf("reconciling treasury account: %w", err)
	}
	return treasury, nil
}

func (r *OnrampRepository) releaseFailedOrder(ctx context.Context, orderID string, status entity.OrderStatus, code, reason string) error {
	return r.tx.do(ctx, func(tx *gorm.DB) error {
		var order entity.OrderRecord
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", orderID).First(&order).Error; err != nil {
			return fmt.Errorf("locking failed order: %w", err)
		}
		if order.Status != string(entity.OrderStatusCreated) {
			return entity.ErrInvalidOrderState
		}
		var reservation entity.TreasuryReservation
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("order_id = ? AND status = ?", orderID, "reserved").First(&reservation).Error; err != nil {
			return fmt.Errorf("locking treasury reservation: %w", err)
		}
		now := time.Now().UTC()
		if err := recordReleasedReserve(tx, order, reservation, "checkout:failed:"+order.ID, now); err != nil {
			return err
		}
		if err := tx.Model(&entity.TreasuryReservation{}).Where("id = ?", reservation.ID).
			Updates(map[string]any{"status": "released", "released_at": now, "updated_at": now}).Error; err != nil {
			return err
		}
		if err := tx.Model(&entity.TreasuryAccount{}).Where("id = ?", reservation.TreasuryID).
			Update("reserved_stroops", gorm.Expr("reserved_stroops - ?", reservation.AmountStroops)).Error; err != nil {
			return err
		}
		if err := tx.Model(&entity.OrderRecord{}).Where("id = ? AND version = ?", order.ID, order.Version).Updates(map[string]any{
			"status": status, "failure_code": code, "failure_stage": "payment", "failure_retryable": false,
			"updated_at": now, "version": order.Version + 1,
		}).Error; err != nil {
			return fmt.Errorf("failing order: %w", err)
		}
		if err := appendOrderEvent(tx, order.ID, order.Version+1, "checkout.failed", order.Status, string(status), now); err != nil {
			return err
		}
		return tx.Model(&entity.IdempotencyRecord{}).Where("created_resource_id = ? AND operation = ?", order.ID, onrampCreateOperation).
			Updates(map[string]any{"state": "failed", "updated_at": now}).Error
	})
}

func baseOrderView(order entity.OrderRecord) usecase.OrderView {
	view := usecase.OrderView{ID: order.ID, Status: entity.OrderStatus(order.Status),
		AssetCode: order.AssetCode, AssetIssuer: order.AssetIssuer,
		FiatAmountMinor: entity.IDR(order.FiatAmountMinor), AssetAmount: entity.Stroops(order.AssetAmountStroops),
		QuoteRate: order.QuoteRate, QuoteAdjustedRate: order.QuoteAdjustedRate,
		QuoteSpreadBPS: order.QuoteSpreadBPS, QuoteSourceAt: order.QuoteSourceAt, QuoteExpiresAt: order.QuoteExpiresAt,
		PaymentMethod: entity.PaymentMethod(derefStr(order.PaymentMethod)),
		CreatedAt:     order.CreatedAt, UpdatedAt: order.UpdatedAt}
	if order.StellarDestination != nil {
		view.StellarDestination = *order.StellarDestination
	} else if order.Direction == "offramp" && order.StellarSource != nil {
		view.StellarDestination = *order.StellarSource
	}
	if order.StellarMemo != nil {
		view.StellarMemo = *order.StellarMemo
	}
	if order.FailureCode != nil {
		view.FailureCode = *order.FailureCode
	}
	return view
}

func (r *OnrampRepository) GetByWallet(ctx context.Context, walletAccount, orderID string) (usecase.OrderView, error) {
	var order entity.OrderRecord
	if err := r.db.WithContext(ctx).Where("id = ? AND wallet_account = ?", orderID, strings.TrimSpace(walletAccount)).First(&order).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return usecase.OrderView{}, usecase.ErrOrderNotFound
		}
		return usecase.OrderView{}, fmt.Errorf("finding wallet order: %w", err)
	}
	return r.orderView(ctx, order)
}

func strPtrIfNotEmpty(value string) *string {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	value = strings.TrimSpace(value)
	return &value
}

func derefStr(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func appendOrderEvent(tx *gorm.DB, orderID string, version int, eventType, previous, next string, now time.Time) error {
	return appendOrderEventFromSource(tx, orderID, version, eventType, previous, next, "api", now)
}

func appendOrderEventFromSource(tx *gorm.DB, orderID string, version int, eventType, previous, next, source string, now time.Time) error {
	id, err := platform.NewID()
	if err != nil {
		return err
	}
	var previousPtr, nextPtr *string
	if previous != "" {
		previousPtr = &previous
	}
	if next != "" {
		nextPtr = &next
	}
	event := entity.OrderEvent{ID: id, OrderID: orderID, AggregateVersion: version, EventType: eventType,
		PreviousStatus: previousPtr, NewStatus: nextPtr, Source: source, CorrelationID: orderID, Metadata: []byte(`{}`), CreatedAt: now}
	if err := tx.Create(&event).Error; err != nil {
		return fmt.Errorf("appending order event: %w", err)
	}
	publicType, ok := usecase.PublicWebhookEventType(eventType)
	if !ok {
		return nil
	}
	return appendPublicWebhookEvent(tx, id, orderID, publicType, next, now)
}

func appendPublicWebhookEvent(tx *gorm.DB, sourceOrderEventID, orderID, eventType, next string, now time.Time) error {
	var order entity.OrderRecord
	if err := tx.Where("id = ?", orderID).First(&order).Error; err != nil {
		return fmt.Errorf("finding order for webhook event: %w", err)
	}
	view := baseOrderView(order)
	if next != "" {
		view.Status = entity.OrderStatus(next)
	}
	if order.Direction == "offramp" && eventType == usecase.EventOrderCompleted {
		var payout entity.OfframpPayout
		if err := tx.Where("order_id = ?", orderID).First(&payout).Error; err != nil {
			return fmt.Errorf("finding completed off-ramp payout for webhook: %w", err)
		}
		simulated := true
		view.Payout = &usecase.PayoutView{
			Reference: payout.ReferenceID, Method: payout.Method, AmountMinor: payout.AmountMinor,
			State: payout.State, Simulated: &simulated,
		}
		var retirement entity.StellarTransaction
		if err := tx.Where("order_id = ? AND purpose = ?", orderID, "retirement").First(&retirement).Error; err != nil {
			return fmt.Errorf("finding completed off-ramp retirement for webhook: %w", err)
		}
		applyOfframpRetirementEvidence(&view, retirement)
	}
	publicID, err := platform.NewID()
	if err != nil {
		return err
	}
	payload, err := usecase.BuildEventEnvelope(publicID, eventType, "sandbox", now, view)
	if err != nil {
		return fmt.Errorf("building webhook event payload: %w", err)
	}
	sourceID := sourceOrderEventID
	webhookEvent := entity.WebhookEvent{ID: publicID, OrderID: &orderID, ClientID: order.ClientID, EventType: eventType,
		APIVersion: usecase.WebhookAPIVersion, CanonicalPayload: payload, SourceOrderEventID: &sourceID, CreatedAt: now}
	if err := tx.Create(&webhookEvent).Error; err != nil {
		return fmt.Errorf("creating webhook event: %w", err)
	}
	outboxID, err := platform.NewID()
	if err != nil {
		return err
	}
	outboxPayload, err := json.Marshal(map[string]string{"event_id": publicID})
	if err != nil {
		return fmt.Errorf("encoding webhook outbox message: %w", err)
	}
	outbox := entity.OutboxMessage{ID: outboxID, Topic: webhookDeliveryTopic, AggregateType: "webhook_event",
		AggregateID: publicID, Payload: outboxPayload, CreatedAt: now, AvailableAt: now}
	if err := tx.Create(&outbox).Error; err != nil {
		return fmt.Errorf("creating webhook outbox message: %w", err)
	}
	return nil
}

func (r *OnrampRepository) orderView(ctx context.Context, order entity.OrderRecord) (usecase.OrderView, error) {
	view := usecase.OrderView{ID: order.ID, Status: entity.OrderStatus(order.Status), AssetCode: order.AssetCode, AssetIssuer: order.AssetIssuer,
		FiatAmountMinor: entity.IDR(order.FiatAmountMinor),
		AssetAmount:     entity.Stroops(order.AssetAmountStroops), QuoteRate: order.QuoteRate, QuoteAdjustedRate: order.QuoteAdjustedRate,
		QuoteSpreadBPS: order.QuoteSpreadBPS, QuoteSourceAt: order.QuoteSourceAt, QuoteExpiresAt: order.QuoteExpiresAt,
		PaymentMethod: entity.PaymentMethod(derefStr(order.PaymentMethod)), CreatedAt: order.CreatedAt, UpdatedAt: order.UpdatedAt}
	if order.StellarDestination != nil {
		view.StellarDestination = *order.StellarDestination
	} else if order.Direction == "offramp" && order.StellarSource != nil {
		view.StellarDestination = *order.StellarSource
	}
	if order.StellarMemo != nil {
		view.StellarMemo = *order.StellarMemo
	}
	if order.FailureCode != nil {
		view.FailureCode = *order.FailureCode
	}
	var checkout entity.PaymentCheckout
	if err := r.db.WithContext(ctx).Where("order_id = ?", order.ID).Order("created_at DESC").First(&checkout).Error; err == nil {
		presentation := ""
		presentationType := ""
		if checkout.PresentationReference != nil {
			presentation = *checkout.PresentationReference
		}
		var metadata struct {
			PresentationType string `json:"presentation_type"`
			PaymentLinkURL   string `json:"payment_link_url"`
		}
		if json.Unmarshal(checkout.Metadata, &metadata) == nil {
			presentationType = metadata.PresentationType
		}
		view.Checkout = &usecase.Checkout{ProviderID: checkout.ProviderCheckoutID, Method: entity.PaymentMethod(checkout.Method), Status: checkout.Status,
			PresentationType: presentationType, PresentationValue: presentation, PaymentLinkURL: metadata.PaymentLinkURL, ExpiresAt: checkout.ExpiresAt}
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return usecase.OrderView{}, fmt.Errorf("finding checkout: %w", err)
	}
	var stellar entity.StellarTransaction
	if err := r.db.WithContext(ctx).Where("order_id = ? AND purpose = ?", order.ID, "transfer").First(&stellar).Error; err == nil && stellar.TransactionHash != nil {
		view.StellarTransactionHash = *stellar.TransactionHash
	} else if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return usecase.OrderView{}, fmt.Errorf("finding stellar transaction: %w", err)
	}
	if order.Direction == "offramp" {
		var payout entity.OfframpPayout
		if err := r.db.WithContext(ctx).Where("order_id = ?", order.ID).First(&payout).Error; err == nil {
			simulation := true
			view.Payout = &usecase.PayoutView{Reference: payout.ReferenceID, Method: payout.Method,
				AmountMinor: payout.AmountMinor, State: payout.State, Simulated: &simulation,
				Disclosure: usecase.SandboxPayoutDisclosureForRetirementStatus("")}
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return usecase.OrderView{}, fmt.Errorf("finding payout: %w", err)
		}
		if err := r.db.WithContext(ctx).Where("order_id = ? AND purpose = ?", order.ID, "deposit").First(&stellar).Error; err == nil && stellar.TransactionHash != nil {
			view.DepositTransactionHash = *stellar.TransactionHash
		} else if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return usecase.OrderView{}, fmt.Errorf("finding deposit transaction: %w", err)
		}
		var retirement entity.StellarTransaction
		if err := r.db.WithContext(ctx).Where("order_id = ? AND purpose = ?", order.ID, "retirement").First(&retirement).Error; err == nil {
			applyOfframpRetirementEvidence(&view, retirement)
		} else if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return usecase.OrderView{}, fmt.Errorf("finding retirement transaction: %w", err)
		}
	}
	return view, nil
}
