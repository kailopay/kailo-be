package usecase

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ReserveLedgerEntryView is the operator-facing audit projection of one
// reserve movement. Positive amounts add to the reserve or its earmarks.
type ReserveLedgerEntryView struct {
	ID            string    `json:"id"`
	EntryType     string    `json:"entry_type"`
	AmountStroops int64     `json:"amount_stroops"`
	Reference     string    `json:"reference"`
	OrderID       string    `json:"order_id,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
}

// ReserveReconciliation proves the relationship between the native-XLM
// reserve and issued or pending KXLM obligations. It is operator-only because
// the figures describe custody state rather than a customer balance.
type ReserveReconciliation struct {
	Network                       string                   `json:"network"`
	Account                       string                   `json:"account"`
	ReserveBalanceStroops         int64                    `json:"reserve_balance_stroops"`
	PendingDeliveriesStroops      int64                    `json:"pending_deliveries_stroops"`
	OutstandingObligationsStroops int64                    `json:"outstanding_obligations_stroops"`
	MinimumReserveStroops         int64                    `json:"minimum_reserve_stroops"`
	OperatingBufferStroops        int64                    `json:"operating_buffer_stroops"`
	AvailableStroops              int64                    `json:"available_stroops"`
	ShortfallStroops              int64                    `json:"shortfall_stroops"`
	InvariantHolds                bool                     `json:"invariant_holds"`
	Entries                       []ReserveLedgerEntryView `json:"entries"`
	ObservedAt                    time.Time                `json:"observed_at"`
}

type ReservePositionReader interface {
	ReadReservePosition(ctx context.Context, network, account string, limit int) (ReserveReconciliation, error)
}

type ReserveUsecase struct {
	reader          ReservePositionReader
	network         string
	account         string
	minimumReserve  int64
	operatingBuffer int64
	now             func() time.Time
}

func NewReserveUsecase(reader ReservePositionReader, network, account string, minimumReserve, operatingBuffer int64, now func() time.Time) (*ReserveUsecase, error) {
	if reader == nil || network == "" || account == "" || now == nil || minimumReserve < 0 || operatingBuffer < 0 {
		return nil, errors.New("valid reserve reconciliation dependencies and configuration are required")
	}
	return &ReserveUsecase{reader: reader, network: network, account: account, minimumReserve: minimumReserve,
		operatingBuffer: operatingBuffer, now: now}, nil
}

func (s *ReserveUsecase) Reconcile(ctx context.Context) (ReserveReconciliation, error) {
	position, err := s.reader.ReadReservePosition(ctx, s.network, s.account, 100)
	if err != nil {
		return ReserveReconciliation{}, err
	}
	position.Network = s.network
	position.Account = s.account
	position.MinimumReserveStroops = s.minimumReserve
	position.OperatingBufferStroops = s.operatingBuffer
	position.AvailableStroops = position.ReserveBalanceStroops - position.OutstandingObligationsStroops - position.PendingDeliveriesStroops
	required := position.OutstandingObligationsStroops + position.PendingDeliveriesStroops + s.minimumReserve
	if shortfall := required - position.ReserveBalanceStroops; shortfall > 0 {
		position.ShortfallStroops = shortfall
	}
	position.InvariantHolds = position.ShortfallStroops == 0
	position.ObservedAt = s.now().UTC()
	return position, nil
}

// EnsureFloor returns an error when the reserve is below its configured floor.
// The runtime composition root calls it during startup so an unsafe deployment
// never begins serving or settling.
func (s *ReserveUsecase) EnsureFloor(ctx context.Context) error {
	reconciliation, err := s.Reconcile(ctx)
	if err != nil {
		return err
	}
	if reconciliation.ReserveBalanceStroops < s.minimumReserve {
		return fmt.Errorf("native XLM reserve %d stroops is below the configured floor %d", reconciliation.ReserveBalanceStroops, s.minimumReserve)
	}
	if !reconciliation.InvariantHolds {
		return fmt.Errorf("native XLM reserve is short by %d stroops after pending deliveries and outstanding obligations", reconciliation.ShortfallStroops)
	}
	return nil
}
