package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/febry3/kailopay-be/internal/entity"
	"github.com/febry3/kailopay-be/internal/platform"
	"github.com/febry3/kailopay-be/internal/usecase"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ReserveRepository reads the append-only reserve ledger for operator
// reconciliation. It never mutates balances; writes happen inside the same
// database transaction as the order or settlement they belong to.
type ReserveRepository struct {
	db *gorm.DB
}

func NewReserveRepository(db *gorm.DB) *ReserveRepository {
	return &ReserveRepository{db: db}
}

func (r *ReserveRepository) ReadReservePosition(ctx context.Context, network, account string, limit int) (usecase.ReserveReconciliation, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	var treasury entity.TreasuryAccount
	err := r.db.WithContext(ctx).Where("network = ? AND public_account = ?", network, account).First(&treasury).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return usecase.ReserveReconciliation{Network: network, Account: account, Entries: []usecase.ReserveLedgerEntryView{}}, nil
	}
	if err != nil {
		return usecase.ReserveReconciliation{}, fmt.Errorf("finding reserve treasury: %w", err)
	}
	position, err := reservePositionFor(r.db.WithContext(ctx), treasury.ID)
	if err != nil {
		return usecase.ReserveReconciliation{}, err
	}
	var rows []entity.ReserveLedgerEntry
	if err := r.db.WithContext(ctx).Where("treasury_id = ?", treasury.ID).
		Order("created_at DESC, id DESC").Limit(limit).Find(&rows).Error; err != nil {
		return usecase.ReserveReconciliation{}, fmt.Errorf("listing reserve ledger: %w", err)
	}
	entries := make([]usecase.ReserveLedgerEntryView, 0, len(rows))
	for _, row := range rows {
		view := usecase.ReserveLedgerEntryView{ID: row.ID, EntryType: row.EntryType, AmountStroops: row.AmountStroops,
			Reference: row.Reference, CreatedAt: row.CreatedAt}
		if row.OrderID != nil {
			view.OrderID = *row.OrderID
		}
		entries = append(entries, view)
	}
	return usecase.ReserveReconciliation{
		Network:                       network,
		Account:                       account,
		ReserveBalanceStroops:         position.Balance,
		PendingDeliveriesStroops:      position.Pending,
		OutstandingObligationsStroops: position.Outstanding,
		Entries:                       entries,
	}, nil
}

var _ usecase.ReservePositionReader = (*ReserveRepository)(nil)

// RecordFunding writes an explicit reserve credit after an operator has funded
// the reserve on-chain. It is idempotent per reference so a re-run bootstrap
// does not double-credit the ledger.
func (r *ReserveRepository) RecordFunding(ctx context.Context, network, account string, amountStroops int64, reference string, now time.Time) error {
	if amountStroops <= 0 || reference == "" {
		return errors.New("reserve funding requires a positive amount and reference")
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var treasury entity.TreasuryAccount
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("network = ? AND public_account = ?", network, account).First(&treasury).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			id, idErr := platform.NewID()
			if idErr != nil {
				return idErr
			}
			treasury = entity.TreasuryAccount{ID: id, Network: network, PublicAccount: account,
				ObservedBalanceStroops: amountStroops, LastReconciledAt: now, CreatedAt: now, UpdatedAt: now}
			if err := tx.Create(&treasury).Error; err != nil {
				return fmt.Errorf("creating treasury for reserve funding: %w", err)
			}
		} else if err != nil {
			return fmt.Errorf("locking treasury for reserve funding: %w", err)
		}
		var existing int64
		if err := tx.Model(&entity.ReserveLedgerEntry{}).Where("treasury_id = ? AND reference = ?", treasury.ID, reference).Count(&existing).Error; err != nil {
			return fmt.Errorf("checking reserve funding reference: %w", err)
		}
		if existing > 0 {
			return nil
		}
		return appendReserveEntry(tx, reserveEntry{TreasuryID: treasury.ID, EntryType: entity.ReserveEntryCredit,
			Amount: amountStroops, Reference: reference, Now: now, Metadata: map[string]string{"source": "bootstrap"}})
	})
}
