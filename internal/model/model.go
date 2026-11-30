package model

import (
	"time"

	"litepay/internal/amount"
)

const (
	Pending  = "PENDING"
	Ready    = "READY"
	Paid     = "PAID"
	Expired  = "EXPIRED"
	Canceled = "CANCELED"
)
const (
	Confirmed   = "confirmed"
	Rejected    = "rejected"
	Ambiguous   = "ambiguous"
	Unconfirmed = "pending"
)

type Order struct {
	SelectionChanges  int        `gorm:"not null;default:0"`
	LastSelectionAt   *time.Time `gorm:"serializer:payment_time"`
	NextExpiryCheckAt time.Time  `gorm:"index:idx_order_expiry_due,priority:2;serializer:payment_time"`
	SigningKeyID      uint       `gorm:"not null;default:0"`
	ID                uint       `gorm:"primaryKey"`
	TradeNo           string     `gorm:"uniqueIndex;not null"`
	OutTradeNo        string     `gorm:"uniqueIndex;not null"`
	Name              string
	OriginUnits       int64 `gorm:"not null;check:origin_units > 0"`
	RateUSD           string
	RateAt            *time.Time `gorm:"serializer:payment_time"`
	PayUnits          int64
	Precision         int
	Provider          string
	Currency          string
	Receiver          string
	CurrencyLimit     string
	Reselect          bool
	MerchantReselect  *bool      // nil for orders that only recorded the effective reselect setting.
	Status            string     `gorm:"index;index:idx_order_expiry_due,priority:1;index:idx_pending_expiry,priority:1;not null;check:status IN ('PENDING','READY','PAID','EXPIRED','CANCELED')"`
	SelectedAt        *time.Time `gorm:"serializer:payment_time"`
	ExpiresAt         time.Time  `gorm:"index;index:idx_pending_expiry,priority:2;serializer:payment_time"`
	PaidAt            *time.Time `gorm:"serializer:payment_time"`
	NotifyURL         string
	ReturnURL         string
	CreatedAt         time.Time `gorm:"serializer:payment_time"`
	UpdatedAt         time.Time `gorm:"serializer:payment_time"`
}

func (o Order) Original() string  { return amount.String(o.OriginUnits) }
func (o Order) PayAmount() string { return paymentAmount(o.PayUnits, o.Precision) }

func paymentAmount(units int64, precision int) string {
	if precision <= 0 || precision > 6 || units%amount.Quantum(precision) != 0 {
		return amount.String(units)
	}
	return amount.Text(units, precision)
}

type Slot struct {
	Provider  string    `gorm:"primaryKey"`
	Currency  string    `gorm:"primaryKey"`
	Units     int64     `gorm:"primaryKey"`
	OrderID   *uint     `gorm:"index;index:idx_slot_cleanup,priority:1"`
	ExpiresAt time.Time `gorm:"index;index:idx_slot_cleanup,priority:2;serializer:payment_time"`
}

// Transaction is both the exchange evidence and its unique consumption record.
// Assets holds all asset details for ambiguous events; those events never become claimable.
// RawAmount keeps the exact original amount text of records rejected for amount reasons
// (invalid_amount / conflicting_amount), so manual reconciliation never depends on rounding.
type Transaction struct {
	AttemptID        *uint `gorm:"index"`
	MasterchainSeqno int64
	LogicalTime      string
	Provider         string `gorm:"primaryKey"`
	EventID          string `gorm:"primaryKey"`
	Reference        string `gorm:"index"`
	Receiver         string
	Currency         string
	Units            int64
	OccurredAt       time.Time `gorm:"index;serializer:payment_time"`
	State            string
	Reason           string
	RawAmount        string
	Assets           string
	OrderID          *uint     `gorm:"uniqueIndex"`
	UpdatedAt        time.Time `gorm:"serializer:payment_time"`
}

func (t Transaction) Amount() string { return amount.String(t.Units) }

type Callback struct {
	SigningKeyID uint      `gorm:"not null;default:0"`
	AttemptBase  int       `gorm:"not null;default:0"`
	AttemptLimit int       `gorm:"not null;default:0"`
	State        string    `gorm:"index;not null;default:queued"`
	LeaseUntil   time.Time `gorm:"serializer:payment_time"`
	Recoveries   int       `gorm:"not null;default:0"`
	OrderID      uint      `gorm:"primaryKey"`
	Attempts     int
	NextAt       time.Time  `gorm:"index:idx_callbacks_pending,where:delivered_at IS NULL;serializer:payment_time"`
	DeliveredAt  *time.Time `gorm:"serializer:payment_time"`
	LastError    string
	UpdatedAt    time.Time `gorm:"serializer:payment_time"`
}
type NotifyLog struct {
	ID         uint `gorm:"primaryKey"`
	OrderID    uint `gorm:"index"`
	Attempt    int
	StatusCode int
	Success    bool
	Error      string
	CreatedAt  time.Time `gorm:"serializer:payment_time"`
}
type ScanCursor struct {
	HistoricalTurn int       `gorm:"not null;default:0"`
	Provider       string    `gorm:"primaryKey"`
	ScannedUntil   time.Time `gorm:"serializer:payment_time"`
	LastSuccess    time.Time `gorm:"serializer:payment_time"`
	LastError      string
	// 未确认到账的补查是独立的一路：它不推进 ScannedUntil，失败只记录在这里。
	PendingError string
	PendingAt    time.Time `gorm:"serializer:payment_time"`
}
type Setting struct {
	ID        uint `gorm:"primaryKey"`
	Payload   string
	UpdatedBy string
	UpdatedAt time.Time `gorm:"serializer:payment_time"`
}
type Credential struct {
	Name      string `gorm:"primaryKey"`
	Value     string
	UpdatedBy string
	UpdatedAt time.Time `gorm:"serializer:payment_time"`
}

// ConfirmationTask survives restarts and the incremental scan cursor. Deadline never slides.
type ConfirmationTask struct {
	Provider   string    `gorm:"primaryKey"`
	EventID    string    `gorm:"primaryKey"`
	OrderID    *uint     `gorm:"index"`
	OccurredAt time.Time `gorm:"serializer:payment_time"`
	Deadline   time.Time `gorm:"index;index:idx_confirmation_expiry,priority:2;serializer:payment_time"`
	State      string    `gorm:"index;index:idx_confirmation_expiry,priority:1"` // pending, resolved, manual_review
	UpdatedAt  time.Time `gorm:"serializer:payment_time"`
}

// TONScanCheckpoint stores the next inclusive LT/hash boundary for one fixed time range.
type TONScanCheckpoint struct {
	Receiver  string    `gorm:"primaryKey"`
	From      time.Time `gorm:"serializer:payment_time"`
	To        time.Time `gorm:"serializer:payment_time"`
	LT        string
	Hash      string
	OldestAt  time.Time `gorm:"serializer:payment_time"`
	Pages     int
	Active    bool
	UpdatedAt time.Time `gorm:"serializer:payment_time"`
}

type CallbackRecovery struct {
	ID               uint `gorm:"primaryKey"`
	OrderID          uint `gorm:"index"`
	Operator         string
	Reason           string
	PreviousAttempts int
	CreatedAt        time.Time `gorm:"serializer:payment_time"`
}

// PaymentAttempt is an immutable payment instruction, including superseded selections.
type PaymentAttempt struct {
	RecoveredFromEvent string
	ID                 uint   `gorm:"primaryKey"`
	OrderID            uint   `gorm:"index;not null"`
	Provider           string `gorm:"index:attempt_match"`
	Receiver           string `gorm:"index:attempt_match"`
	Currency           string `gorm:"index:attempt_match"`
	Units              int64  `gorm:"index:attempt_match"`
	Precision          int
	SelectedAt         time.Time `gorm:"serializer:payment_time"`
	ExpiresAt          time.Time `gorm:"serializer:payment_time"`
	SettleUntil        time.Time `gorm:"index;serializer:payment_time"`
	RateUSD            string
	RateAt             *time.Time `gorm:"serializer:payment_time"`
	CreatedAt          time.Time  `gorm:"serializer:payment_time"`
}

type SigningKey struct {
	ID        uint       `gorm:"primaryKey"`
	Token     string     `gorm:"not null"`
	RetiredAt *time.Time `gorm:"serializer:payment_time"`
	CreatedAt time.Time  `gorm:"serializer:payment_time"`
}

type IntegrationHealth struct {
	DiscoveryPending    int64  `gorm:"not null;default:0"`
	DiscoveryLagSeconds int64  `gorm:"not null;default:0"`
	Generation          string `gorm:"not null;default:''"`
	Missing             int64  `gorm:"not null;default:0"`
	Name                string `gorm:"primaryKey"`
	Source              string
	ReportedAt          int64
	ReceivedAt          time.Time `gorm:"serializer:payment_time"`
	LastSuccessAt       time.Time `gorm:"serializer:payment_time"`
	Healthy             bool
	Pending             int64
	Failures            int64
	Conflicts           int64
}

type GatewayRecovery struct {
	ID           uint   `gorm:"primaryKey"`
	Generation   string `gorm:"not null"`
	Acknowledged bool   `gorm:"not null;default:false"`
	Reason       string
	CreatedAt    time.Time `gorm:"serializer:payment_time"`
}

// An authenticated merchant cancellation also fences a delayed future creation.
type CancellationIntent struct {
	OutTradeNo string    `gorm:"primaryKey"`
	TradeNo    string    `gorm:"uniqueIndex"`
	CreatedAt  time.Time `gorm:"serializer:payment_time"`
}

type PaymentRecovery struct {
	ID        uint `gorm:"primaryKey"`
	OrderID   uint `gorm:"index"`
	AttemptID uint
	Provider  string
	EventID   string
	Operator  string
	Reason    string
	CreatedAt time.Time `gorm:"serializer:payment_time"`
}

// HistoricalScan is an audited, resumable administrative request; it never changes a
// closed order's status. Evidence must still pass normal provider and finality validation.
type HistoricalScan struct {
	CoverageAfter time.Time `gorm:"serializer:payment_time"`
	RequiredAfter time.Time `gorm:"serializer:payment_time"`
	Priority      int       `gorm:"not null;default:0;index:idx_hist_dispatch,priority:3"`
	ChunkMillis   int64     `gorm:"not null;default:3600000"`
	Automatic     bool      `gorm:"not null;default:false;index:idx_final_pass,priority:1;index:idx_hist_auto,priority:1"`
	ID            uint      `gorm:"primaryKey;index:idx_hist_auto,priority:4"`
	OrderID       uint      `gorm:"index"`
	AttemptID     uint
	Provider      string    `gorm:"index:idx_final_pass,priority:2;index:idx_hist_dispatch,priority:1;index:idx_hist_pending,priority:1;index:idx_hist_auto,priority:2"`
	Receiver      string    `gorm:"index:idx_final_pass,priority:3;index:idx_hist_auto,priority:3"`
	From          time.Time `gorm:"serializer:payment_time"`
	To            time.Time `gorm:"serializer:payment_time"`
	Cursor        time.Time `gorm:"serializer:payment_time"`
	ChunkTo       time.Time `gorm:"serializer:payment_time"`
	LT            string
	Hash          string
	OldestAt      time.Time `gorm:"serializer:payment_time"`
	Pages         int
	State         string `gorm:"index:idx_final_pass,priority:4;index:idx_hist_dispatch,priority:2;index:idx_hist_pending,priority:2"`
	LastError     string
	Operator      string
	Reason        string
	CreatedAt     time.Time `gorm:"index:idx_final_pass,priority:5;serializer:payment_time"`
	UpdatedAt     time.Time `gorm:"index:idx_hist_pending,priority:3;index:idx_hist_dispatch,priority:4;serializer:payment_time"`
}

// Real, completed API coverage. Reusing it never refreshes ObservedAt.
type HistoryCoverage struct {
	ID         uint      `gorm:"primaryKey"`
	Provider   string    `gorm:"index:idx_coverage,priority:1"`
	Receiver   string    `gorm:"index:idx_coverage,priority:2"`
	From       time.Time `gorm:"index:idx_coverage,priority:3;serializer:payment_time"`
	To         time.Time `gorm:"serializer:payment_time"`
	ObservedAt time.Time `gorm:"index;serializer:payment_time"`
	ScanID     uint      `gorm:"index"`
}

func (a PaymentAttempt) Amount() string {
	return paymentAmount(a.Units, a.Precision)
}

func (o Order) PaymentPhase(now time.Time) string {
	switch o.Status {
	case Paid:
		return "paid"
	case Canceled, Expired:
		return "closed"
	case Pending, Ready:
		if !now.Before(o.ExpiresAt) {
			if o.Status == Ready {
				return "settling"
			}
			return "closed"
		}
		return "accepting_payment"
	default:
		return "closed"
	}
}

// CancellationReview records funds requiring an external refund after merchant cancellation.
// Order and transaction payment state remain the original receipt evidence.
type CancellationReview struct {
	ID               uint   `gorm:"primaryKey"`
	OrderID          uint   `gorm:"not null;index"`
	Provider         string `gorm:"not null;uniqueIndex:cancellation_event"`
	EventID          string `gorm:"not null;uniqueIndex:cancellation_event"`
	State            string `gorm:"not null;default:open"`
	ReviewGeneration string
	Operator         string
	Reason           string
	RefundReference  string
	ResolvedAt       *time.Time `gorm:"serializer:payment_time"`
	CreatedAt        time.Time  `gorm:"serializer:payment_time"`
	UpdatedAt        time.Time  `gorm:"serializer:payment_time"`
}

type CancellationReviewAudit struct {
	ID              uint `gorm:"primaryKey"`
	ReviewID        uint `gorm:"not null;index"`
	Generation      string
	Operator        string
	Reason          string
	RefundReference string
	CreatedAt       time.Time `gorm:"serializer:payment_time"`
}
