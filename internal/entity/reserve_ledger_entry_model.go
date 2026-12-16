package entity

import "time"

// ReserveLedgerEntry is an append-only, auditable movement on the anchor's
// native-XLM reserve. amount_stroops is signed: credits and pending/obligation
// additions are positive, debits and releases are negative. Reads must derive
// balances from sums, never from mutable columns, so every movement is
// replayable.
type ReserveLedgerEntry struct {
	ID            string    `gorm:"type:uuid;primaryKey"`
	TreasuryID    string    `gorm:"type:uuid;not null;index"`
	OrderID       *string   `gorm:"type:uuid;index"`
	EntryType     string    `gorm:"type:text;not null;index"`
	AmountStroops int64     `gorm:"not null"`
	Reference     string    `gorm:"type:text;not null"`
	Metadata      []byte    `gorm:"type:jsonb"`
	CreatedAt     time.Time `gorm:"not null;index"`
}

func (ReserveLedgerEntry) TableName() string { return "reserve_ledger_entries" }

const (
	ReserveEntryCredit            = "credit"
	ReserveEntryDebit             = "debit"
	ReserveEntryPendingDelivery   = "pending_delivery"
	ReserveEntryPendingRelease    = "pending_release"
	ReserveEntryObligation        = "obligation"
	ReserveEntryObligationRelease = "obligation_release"
	ReserveEntryAdjustment        = "adjustment"
)
