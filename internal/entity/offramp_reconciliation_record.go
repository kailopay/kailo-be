package entity

import "time"

type OfframpReconciliationRecord struct {
	ID              string    `gorm:"type:uuid;primaryKey"`
	OrderID         *string   `gorm:"type:uuid;index"`
	TransactionHash string    `gorm:"type:text;not null;index"`
	Sender          string    `gorm:"type:text;not null;default:''"`
	AssetCode       string    `gorm:"type:text;not null;default:''"`
	AssetIssuer     string    `gorm:"type:text;not null;default:''"`
	AmountStroops   int64     `gorm:"not null;default:0"`
	Memo            string    `gorm:"type:text;not null;default:''"`
	Reason          string    `gorm:"type:text;not null"`
	CreatedAt       time.Time `gorm:"not null"`
}

func (OfframpReconciliationRecord) TableName() string { return "offramp_reconciliation_records" }
