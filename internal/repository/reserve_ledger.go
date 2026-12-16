package repository

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/febry3/kailopay-be/internal/entity"
	"github.com/febry3/kailopay-be/internal/platform"
	"github.com/febry3/kailopay-be/internal/usecase"
	"gorm.io/gorm"
)

// reservePosition is the signed sum of every reserve-ledger entry class.
// Balances are derived, never stored, so a reservation, confirmation, or
// release can be replayed from the ledger alone.
type reservePosition struct {
	Balance     int64
	Pending     int64
	Outstanding int64
}

func reservePositionFor(tx *gorm.DB, treasuryID string) (reservePosition, error) {
	var position reservePosition
	err := tx.Raw(`SELECT
		COALESCE(SUM(CASE WHEN entry_type IN (?, ?, ?) THEN amount_stroops ELSE 0 END), 0) AS balance,
		COALESCE(SUM(CASE WHEN entry_type IN (?, ?) THEN amount_stroops ELSE 0 END), 0) AS pending,
		COALESCE(SUM(CASE WHEN entry_type IN (?, ?) THEN amount_stroops ELSE 0 END), 0) AS outstanding
		FROM reserve_ledger_entries WHERE treasury_id = ?`,
		entity.ReserveEntryCredit, entity.ReserveEntryDebit, entity.ReserveEntryAdjustment,
		entity.ReserveEntryPendingDelivery, entity.ReserveEntryPendingRelease,
		entity.ReserveEntryObligation, entity.ReserveEntryObligationRelease,
		treasuryID).Scan(&position).Error
	if err != nil {
		return reservePosition{}, fmt.Errorf("reading reserve ledger position: %w", err)
	}
	return position, nil
}

// seedReserveLedger records the first observed funding as a credit. Later
// balance changes are deliberately not credited here: on-chain movements must
// be audited and credited explicitly by an operator or bootstrap command.
func seedReserveLedger(tx *gorm.DB, treasury entity.TreasuryAccount, now time.Time) error {
	var count int64
	if err := tx.Model(&entity.ReserveLedgerEntry{}).Where("treasury_id = ?", treasury.ID).Count(&count).Error; err != nil {
		return fmt.Errorf("checking reserve ledger: %w", err)
	}
	if count > 0 || treasury.ObservedBalanceStroops <= 0 {
		return nil
	}
	return appendReserveEntry(tx, reserveEntry{
		TreasuryID: treasury.ID,
		EntryType:  entity.ReserveEntryCredit,
		Amount:     treasury.ObservedBalanceStroops,
		Reference:  "bootstrap:observed-balance",
		Now:        now,
		Metadata:   map[string]string{"source": "first-observed-balance"},
	})
}

type reserveEntry struct {
	TreasuryID string
	OrderID    *string
	EntryType  string
	Amount     int64
	Reference  string
	Now        time.Time
	Metadata   map[string]string
}

func appendReserveEntry(tx *gorm.DB, entry reserveEntry) error {
	if entry.TreasuryID == "" || entry.EntryType == "" || entry.Amount == 0 || entry.Reference == "" {
		return errors.New("reserve ledger entry requires treasury, type, nonzero amount, and reference")
	}
	id, err := platform.NewID()
	if err != nil {
		return err
	}
	var metadata []byte
	if len(entry.Metadata) > 0 {
		metadata, err = json.Marshal(entry.Metadata)
		if err != nil {
			return fmt.Errorf("encoding reserve ledger metadata: %w", err)
		}
	}
	row := entity.ReserveLedgerEntry{ID: id, TreasuryID: entry.TreasuryID, OrderID: entry.OrderID,
		EntryType: entry.EntryType, AmountStroops: entry.Amount, Reference: entry.Reference,
		Metadata: metadata, CreatedAt: entry.Now}
	if err := tx.Create(&row).Error; err != nil {
		return fmt.Errorf("appending reserve ledger entry: %w", err)
	}
	return nil
}

// reserveRequiredForDelivery returns how much native XLM the reserve must cover
// for one new order. Native delivery earmarks the delivered amount plus the fee
// buffer. KXLM delivery adds a one-for-one obligation and only reserves the fee
// buffer in the treasury account.
func reserveRequiredForDelivery(assetCode string, delivered, feeBuffer entity.Stroops) int64 {
	return int64(delivered + feeBuffer)
}

// recordConfirmedReserve turns an earmark into a real reserve movement. Native
// delivery debits the full delivered amount plus fee and clears the pending
// delivery. KXLM delivery consumes only the fee reservation; its issuance
// obligation remains outstanding until the asset is clawed back on sell.
func recordConfirmedReserve(tx *gorm.DB, order entity.OrderRecord, reservation entity.TreasuryReservation, intentID string, now time.Time) error {
	orderID := order.ID
	reference := "settlement:confirmed:" + intentID
	if err := appendReserveEntry(tx, reserveEntry{TreasuryID: reservation.TreasuryID, OrderID: &orderID,
		EntryType: entity.ReserveEntryDebit, Amount: -reservation.AmountStroops, Reference: reference, Now: now,
		Metadata: map[string]string{"asset_code": order.AssetCode}}); err != nil {
		return err
	}
	if order.AssetCode == usecase.NativeXLMAssetCode {
		return appendReserveEntry(tx, reserveEntry{TreasuryID: reservation.TreasuryID, OrderID: &orderID,
			EntryType: entity.ReserveEntryPendingRelease, Amount: -reservation.AmountStroops, Reference: reference, Now: now,
			Metadata: map[string]string{"reason": "delivery_confirmed"}})
	}
	return nil
}

// recordReleasedReserve frees an order's reserve earmark or KXLM obligation
// after a terminal failure, checkout failure, or expiry.
func recordReleasedReserve(tx *gorm.DB, order entity.OrderRecord, reservation entity.TreasuryReservation, reference string, now time.Time) error {
	orderID := order.ID
	if order.AssetCode == usecase.NativeXLMAssetCode {
		return appendReserveEntry(tx, reserveEntry{TreasuryID: reservation.TreasuryID, OrderID: &orderID,
			EntryType: entity.ReserveEntryPendingRelease, Amount: -reservation.AmountStroops, Reference: reference, Now: now,
			Metadata: map[string]string{"reason": "reservation_released"}})
	}
	var obligations int64
	if err := tx.Model(&entity.ReserveLedgerEntry{}).Where("order_id = ? AND entry_type = ?", order.ID, entity.ReserveEntryObligation).Count(&obligations).Error; err != nil {
		return fmt.Errorf("checking KXLM obligation: %w", err)
	}
	if obligations == 0 {
		// Historical KXLM orders predate the reserve ledger. They must not
		// create a negative obligation when they fail or expire.
		return nil
	}
	return appendReserveEntry(tx, reserveEntry{TreasuryID: reservation.TreasuryID, OrderID: &orderID,
		EntryType: entity.ReserveEntryObligationRelease, Amount: -order.AssetAmountStroops, Reference: reference, Now: now,
		Metadata: map[string]string{"reason": "issuance_released"}})
}

// releaseKXLMObligation records that a confirmed sell destroyed the issued
// KXLM, removing the matching one-for-one reserve obligation. The sandbox has
// one issuing treasury per network.
func releaseKXLMObligation(tx *gorm.DB, order entity.OrderRecord, reference string, now time.Time) error {
	if order.AssetCode != usecase.KXLMAssetCode {
		return nil
	}
	var treasury entity.TreasuryAccount
	err := tx.Where("network = ?", order.Network).Order("created_at").First(&treasury).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("finding issuing treasury: %w", err)
	}
	position, err := reservePositionFor(tx, treasury.ID)
	if err != nil {
		return err
	}
	if position.Outstanding <= 0 {
		return nil
	}
	amount := order.AssetAmountStroops
	if amount > position.Outstanding {
		amount = position.Outstanding
	}
	orderID := order.ID
	return appendReserveEntry(tx, reserveEntry{TreasuryID: treasury.ID, OrderID: &orderID,
		EntryType: entity.ReserveEntryObligationRelease, Amount: -amount, Reference: reference, Now: now,
		Metadata: map[string]string{"reason": "offramp_redemption"}})
}
