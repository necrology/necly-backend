package domain

import (
	"math"
	"time"
)

type UserRole string

const (
	RoleCustomer UserRole = "customer"
	RoleAdmin    UserRole = "admin"
	RoleSeller   UserRole = "seller"
)

type User struct {
	ID              string     `json:"id" gorm:"type:uuid;primaryKey"`
	Email           string     `json:"email" gorm:"uniqueIndex:uni_users_email;not null"`
	Name            string     `json:"name" gorm:"not null"`
	PasswordHash    string     `json:"-" gorm:"not null"`
	Role            UserRole   `json:"role" gorm:"type:varchar(24);not null;default:customer"`
	Active          bool       `json:"active" gorm:"not null;default:true;index"`
	EmailVerifiedAt *time.Time `json:"email_verified_at"`
	GoogleSubject   *string    `json:"-" gorm:"uniqueIndex:uni_users_google_subject"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
	DeletedAt       *time.Time `json:"-" gorm:"index"`
}

type RefreshToken struct {
	ID        string     `json:"id" gorm:"type:uuid;primaryKey"`
	UserID    string     `json:"user_id" gorm:"type:uuid;not null;index"`
	TokenHash string     `json:"-" gorm:"size:64;uniqueIndex;not null"`
	ExpiresAt time.Time  `json:"expires_at" gorm:"not null;index"`
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
	UserAgent string     `json:"-"`
	IPAddress string     `json:"-"`
	CreatedAt time.Time  `json:"created_at"`
}

type EmailVerificationToken struct {
	ID        string     `json:"id" gorm:"type:uuid;primaryKey"`
	UserID    string     `json:"user_id" gorm:"type:uuid;not null;index"`
	TokenHash string     `json:"-" gorm:"size:64;uniqueIndex;not null"`
	ExpiresAt time.Time  `json:"expires_at" gorm:"not null;index"`
	UsedAt    *time.Time `json:"used_at,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
}

// PasswordResetToken is a single-use, hashed "lupa kata sandi" token.
type PasswordResetToken struct {
	ID        string     `json:"id" gorm:"type:uuid;primaryKey"`
	UserID    string     `json:"user_id" gorm:"type:uuid;not null;index"`
	TokenHash string     `json:"-" gorm:"size:64;uniqueIndex;not null"`
	ExpiresAt time.Time  `json:"expires_at" gorm:"not null;index"`
	UsedAt    *time.Time `json:"used_at,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
}

// IssueReport is a "Laporan Kendala" submission. The order number is stored as
// text rather than a foreign key on purpose: a report outlives the order it
// refers to, and the admin still needs to read it afterwards.
type IssueReport struct {
	ID          string     `json:"id" gorm:"type:uuid;primaryKey"`
	Name        string     `json:"name" gorm:"not null"`
	Email       string     `json:"email" gorm:"not null;index"`
	OrderNumber string     `json:"order_number" gorm:"not null;index"`
	Category    string     `json:"category" gorm:"not null"`
	Message     string     `json:"message" gorm:"not null"`
	Status      string     `json:"status" gorm:"size:24;not null;default:new"`
	IPAddress   string     `json:"-" gorm:"size:45"`
	CreatedAt   time.Time  `json:"created_at" gorm:"index"`
	HandledAt   *time.Time `json:"handled_at,omitempty"`
}

type Category struct {
	ID          string     `json:"id" gorm:"type:uuid;primaryKey"`
	Name        string     `json:"name" gorm:"not null"`
	Slug        string     `json:"slug" gorm:"uniqueIndex;not null"`
	Description string     `json:"description"`
	ImageURL    string     `json:"image_url"`
	Active      bool       `json:"active" gorm:"not null;default:true;index"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	DeletedAt   *time.Time `json:"-" gorm:"index"`
}

type Product struct {
	ID          string    `json:"id" gorm:"type:uuid;primaryKey"`
	CategoryID  string    `json:"category_id" gorm:"type:uuid;not null;index"`
	Category    *Category `json:"category,omitempty" gorm:"foreignKey:CategoryID"`
	Name        string    `json:"name" gorm:"not null"`
	Slug        string    `json:"slug" gorm:"uniqueIndex;not null"`
	Description string    `json:"description"`
	ImageURL    string    `json:"image_url"`
	// IconURL is the public brand icon shown next to the product. It is a
	// separate field from the catalog photo so the two can change independently.
	IconURL string `json:"icon_url"`
	Active  bool   `json:"active" gorm:"not null;default:true;index"`
	// ComingSoon marks a product that is visible in the catalog but cannot be
	// purchased yet. It is stored separately from Active: an inactive product
	// stays hidden, while an active coming-soon product is shown with the flag
	// and rejected by checkout.
	ComingSoon bool `json:"coming_soon" gorm:"not null;default:false"`
	// Labels and DeviceOptions are authored by administrators (migrations
	// 006/007). They are part of the product DTO so the admin catalog reflects
	// the stored configuration instead of silently dropping the columns.
	Labels        StringArray    `json:"labels" gorm:"type:text[];not null;default:'{}'"`
	DeviceOptions IntArray       `json:"device_options" gorm:"type:integer[];not null;default:'{}'"`
	CreatedAt     time.Time      `json:"created_at"`
	UpdatedAt     time.Time      `json:"updated_at"`
	DeletedAt     *time.Time     `json:"-" gorm:"index"`
	Prices        []ProductPrice `json:"prices,omitempty" gorm:"foreignKey:ProductID"`
}

type ProductWithStock struct {
	Product
	Prices []ProductPriceWithStock `json:"prices,omitempty"`
}

type ProductPriceWithStock struct {
	ProductPrice
	AvailableSlots int `json:"available_slots"`
	// MaxDistinctAccounts is the number of distinct inventory accounts with an
	// available slot for this price. When an authenticated customer is known,
	// accounts already used by that customer for the same product are excluded.
	// On the anonymous public catalog path this value is NOT filtered per
	// customer; it only counts accounts that currently have a free slot.
	MaxDistinctAccounts int `json:"max_distinct_accounts"`
}

type ProductDuration struct {
	ID        string    `json:"id" gorm:"type:uuid;primaryKey"`
	Name      string    `json:"name" gorm:"not null"`
	Days      int       `json:"days" gorm:"not null"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type ProductPrice struct {
	ID         string           `json:"id" gorm:"type:uuid;primaryKey"`
	ProductID  string           `json:"product_id" gorm:"type:uuid;not null;index"`
	Product    *Product         `json:"product,omitempty" gorm:"foreignKey:ProductID"`
	DurationID string           `json:"duration_id" gorm:"type:uuid;not null;index"`
	Duration   *ProductDuration `json:"duration,omitempty" gorm:"foreignKey:DurationID"`
	Amount     int64            `json:"amount" gorm:"not null;check:amount >= 0"`
	// BaseAmount and AdminFee describe how Amount was derived. They are stored
	// so the admin form and the public price scheme can show the calculation
	// instead of a hardcoded "Biaya Admin Rp0". Amount remains the price a
	// member pays for one slot and is what checkout charges.
	BaseAmount    int64     `json:"base_amount" gorm:"not null;default:0"`
	AdminFee      int64     `json:"admin_fee" gorm:"not null;default:0"`
	MemberSlots   int       `json:"member_slots" gorm:"not null;default:5"`
	AdminIncluded bool      `json:"admin_included" gorm:"not null;default:false"`
	Currency      string    `json:"currency" gorm:"size:3;not null;default:IDR"`
	Active        bool      `json:"active" gorm:"not null;default:true;index"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type InventoryAccount struct {
	ID        string `json:"id" gorm:"type:uuid;primaryKey"`
	ProductID string `json:"product_id" gorm:"type:uuid;not null;index"`
	// Product is the association the admin inventory list preloads. Without a
	// declared relation GORM rejects Preload("Product") and the list endpoint
	// answers 500.
	Product *Product `json:"product,omitempty" gorm:"foreignKey:ProductID"`
	// Label is the operator-facing name of this account (for example
	// "Akun utama" or "Akun cadangan"). SharingLimit caps how many slot rows may
	// be created against the account; one slot is one sellable seat.
	Label                string `json:"label" gorm:"size:120;not null;default:''"`
	EncryptedCredentials []byte `json:"-" gorm:"not null"`
	// AccountEmail is the login address of the subscription account. It is
	// stored separately so the OTP lookup can find the mailbox without
	// decrypting every credential row. It is read-only from the API.
	AccountEmail string `json:"account_email" gorm:"column:account_email;not null;default:''"`
	// MailboxAppPasswordEncrypted is the Gmail app password used to read the
	// account's own mailbox. It is write-only and always cleared on response.
	MailboxAppPasswordEncrypted []byte `json:"-" gorm:"column:mailbox_app_password_encrypted"`
	// HasMailboxAppPassword is a non-secret marker set by the repository before
	// it clears the ciphertext. It lets the response describe the OTP source
	// without ever carrying the app password into the service layer.
	HasMailboxAppPassword bool `json:"-" gorm:"-"`
	// MailboxIMAPHost is the hostname (optionally host:port) of the account
	// mailbox. It is not a secret and is shown to the administrator.
	MailboxIMAPHost string `json:"mailbox_imap_host" gorm:"column:mailbox_imap_host;not null;default:'imap.gmail.com'"`
	// OTPSecretEncrypted is the TOTP seed sealed by CredentialCipher. It is
	// write-only: every read path clears it and only OTPConfigured is exposed.
	OTPSecretEncrypted []byte     `json:"-" gorm:"column:otp_secret_encrypted"`
	Status             string     `json:"status" gorm:"size:24;not null;default:active;index"`
	SharingLimit       int        `json:"sharing_limit" gorm:"not null;default:1"`
	ExpiresAt          *time.Time `json:"expires_at,omitempty"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
	// Slot counters and account-level presentation fields are derived from
	// inventory_slots and never stored on the account row. The list endpoint
	// exposes them so the dashboard can show capacity without issuing one query
	// per account.
	TotalSlots     int `json:"total_slots" gorm:"-"`
	AvailableSlots int `json:"available_slots" gorm:"-"`
	UsedSlots      int `json:"used_slots" gorm:"-"`
	// RemainingSlots is the legacy total headroom under the effective sharing
	// limit: available slots plus slots that could still be created. It is kept
	// for existing clients, but it must not be read as sellable stock.
	RemainingSlots int `json:"remaining_slots" gorm:"-"`
	// SellableSlots is the number of available slot rows: the seats checkout
	// can actually reserve right now.
	SellableSlots int `json:"sellable_slots" gorm:"-"`
	// CreatableSlots is the remaining room for new slot rows under the effective
	// sharing limit, before any new row is inserted.
	CreatableSlots int  `json:"creatable_slots" gorm:"-"`
	CanCreateSlots bool `json:"can_create_slots" gorm:"-"`
	// HasSlots is false for an account that has no inventory_slots yet. Such an
	// account cannot serve an order even though its lifetime capacity may be 5.
	HasSlots bool `json:"has_slots" gorm:"-"`
	// Sellable keeps its historical meaning: the account itself is active and
	// unexpired. Read SellableSlots/HasSlots to know whether it can sell now.
	Sellable bool `json:"sellable" gorm:"-"`
	// UsedUsers is the number of distinct active buyers on this account. It is
	// deliberately separate from UsedSlots: a repeated buyer can occupy more
	// than one slot without consuming another five-user seat.
	UsedUsers int `json:"used_users" gorm:"-"`
	// AssignedUsers is kept for older dashboard clients. It mirrors UsedUsers.
	AssignedUsers int `json:"assigned_users" gorm:"-"`
	// DaysRemaining is nil when the account has no expiry, so the dashboard can
	// distinguish "unlimited" from "expires today" (zero).
	DaysRemaining *int `json:"days_remaining" gorm:"-"`
	OTPConfigured bool `json:"otp_configured" gorm:"-"`
	// OTPInboxConfigured/source describe where an OTP lookup will read mail:
	// the account's own mailbox when an app password is stored ("direct"), the
	// central OTP_IMAP_* mailbox ("central"), or nowhere ("none").
	OTPInboxConfigured bool   `json:"otp_inbox_configured" gorm:"-"`
	OTPInboxSource     string `json:"otp_inbox_source" gorm:"-"`
	// NeedsReview marks a legacy account above the five-user sharing limit. Its
	// existing slots stay usable, but no new slot may be provisioned until an
	// administrator lowers the limit to five or less.
	NeedsReview bool `json:"needs_review" gorm:"-"`
}

// InventorySlotAssignment is the read-only admin view of a slot. It joins the
// owning order and the customer that reserved it so an operator can answer
// "who has this seat?" without a second query. The account credentials are not
// part of this shape.
type InventorySlotAssignment struct {
	ID                 string     `json:"id"`
	InventoryAccountID string     `json:"inventory_account_id"`
	ProductPriceID     string     `json:"product_price_id"`
	Status             string     `json:"status"`
	ReservedBy         *string    `json:"reserved_by,omitempty"`
	ReservedUntil      *time.Time `json:"reserved_until,omitempty"`
	OrderItemID        *string    `json:"order_item_id,omitempty"`
	OrderID            *string    `json:"order_id,omitempty"`
	OrderNumber        *string    `json:"order_number,omitempty"`
	PaymentStatus      *string    `json:"payment_status,omitempty"`
	ReservedEmail      *string    `json:"reserved_email,omitempty"`
	ReservedName       *string    `json:"reserved_name,omitempty"`
	ActivatedAt        *time.Time `json:"activated_at,omitempty"`
	AccessExpiresAt    *time.Time `json:"access_expires_at,omitempty"`
	DaysRemaining      *int       `json:"days_remaining"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
}

type InventorySlot struct {
	ID                 string     `json:"id" gorm:"type:uuid;primaryKey"`
	InventoryAccountID string     `json:"inventory_account_id" gorm:"type:uuid;not null;index"`
	ProductPriceID     string     `json:"product_price_id" gorm:"type:uuid;not null;index"`
	Status             string     `json:"status" gorm:"size:24;not null;default:available;index"`
	ReservedBy         *string    `json:"reserved_by,omitempty" gorm:"type:uuid;index"`
	ReservedUntil      *time.Time `json:"reserved_until,omitempty" gorm:"index"`
	OrderItemID        *string    `json:"order_item_id,omitempty" gorm:"type:uuid;index"`
	ActivatedAt        *time.Time `json:"activated_at,omitempty"`
	AccessExpiresAt    *time.Time `json:"access_expires_at,omitempty"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
}

// DaysRemaining converts an expiry into a whole, non-negative day count. A nil
// expiry means "no limit" and stays nil; a past expiry is zero rather than a
// negative number the dashboard would have to special-case.
func DaysRemaining(expiresAt *time.Time, now time.Time) *int {
	if expiresAt == nil {
		return nil
	}
	days := int(math.Ceil(expiresAt.Sub(now).Hours() / 24))
	if days < 0 {
		days = 0
	}
	return &days
}

type Cart struct {
	ID        string     `json:"id" gorm:"type:uuid;primaryKey"`
	UserID    string     `json:"user_id" gorm:"type:uuid;not null;index"`
	Items     []CartItem `json:"items,omitempty" gorm:"foreignKey:CartID"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
}

type CartItem struct {
	ID             string        `json:"id" gorm:"type:uuid;primaryKey"`
	CartID         string        `json:"cart_id" gorm:"type:uuid;not null;index"`
	ProductPriceID string        `json:"product_price_id" gorm:"type:uuid;not null;index"`
	ProductPrice   *ProductPrice `json:"product_price,omitempty" gorm:"foreignKey:ProductPriceID"`
	Quantity       int           `json:"quantity" gorm:"not null;check:quantity > 0"`
	CreatedAt      time.Time     `json:"created_at"`
	UpdatedAt      time.Time     `json:"updated_at"`
}

// CheckoutAttempt is the persisted ledger entry for one owner-scoped
// idempotency key. It is written before any provider call so an interrupted
// request can be reconciled instead of charging twice.
type CheckoutAttempt struct {
	ID                 string    `json:"-" gorm:"type:uuid;primaryKey"`
	UserID             string    `json:"-" gorm:"type:uuid;not null;uniqueIndex:uni_checkout_attempts_user_key"`
	IdempotencyKey     string    `json:"-" gorm:"size:128;not null;uniqueIndex:uni_checkout_attempts_user_key"`
	RequestFingerprint string    `json:"-" gorm:"size:64;not null"`
	State              string    `json:"-" gorm:"size:24;not null;default:started"`
	OrderID            *string   `json:"-" gorm:"type:uuid"`
	Provider           *string   `json:"-" gorm:"size:32"`
	ProviderPaymentID  *string   `json:"-" gorm:"size:255"`
	CheckoutURL        *string   `json:"-"`
	ErrorCode          *string   `json:"-" gorm:"size:64"`
	CreatedAt          time.Time `json:"-"`
	UpdatedAt          time.Time `json:"-"`
}

type OrderStatus string

const (
	OrderPending    OrderStatus = "pending_payment"
	OrderPaid       OrderStatus = "paid"
	OrderFulfilling OrderStatus = "fulfilling"
	OrderProcessing OrderStatus = "processing"
	OrderShipped    OrderStatus = "shipped"
	OrderDelivered  OrderStatus = "delivered"
	OrderCompleted  OrderStatus = "completed"
	OrderCancelled  OrderStatus = "cancelled"
	OrderExpired    OrderStatus = "expired"
	OrderRefunded   OrderStatus = "refunded"
)

type Order struct {
	ID              string      `json:"id" gorm:"type:uuid;primaryKey"`
	Number          string      `json:"number" gorm:"uniqueIndex;not null"`
	UserID          string      `json:"user_id" gorm:"type:uuid;not null;index"`
	VoucherID       *string     `json:"voucher_id,omitempty" gorm:"type:uuid;index"`
	Status          OrderStatus `json:"status" gorm:"size:32;not null;index"`
	Subtotal        int64       `json:"subtotal" gorm:"not null"`
	Discount        int64       `json:"discount" gorm:"not null;default:0"`
	Total           int64       `json:"total" gorm:"not null"`
	Currency        string      `json:"currency" gorm:"size:3;not null;default:IDR"`
	PaymentDueAt    time.Time   `json:"payment_due_at"`
	ShippingAddress string      `json:"shipping_address"`
	Notes           string      `json:"notes"`
	IdempotencyKey  string      `json:"-" gorm:"size:128;not null"`
	// RequestFingerprint is the canonical hash that makes a replay safe. Older
	// rows created before migration 010 keep NULL and are rejected as
	// idempotency conflicts rather than guessed.
	RequestFingerprint *string `json:"-" gorm:"size:64"`
	// ArchivedAt records when a buyer hid this terminal order from their history.
	// The order and every related financial/delivery record remain intact.
	ArchivedAt *time.Time  `json:"archived_at,omitempty" gorm:"index"`
	Items      []OrderItem `json:"items,omitempty" gorm:"foreignKey:OrderID"`
	Payments   []Payment   `json:"payments,omitempty" gorm:"foreignKey:OrderID"`
	// Customer backs the admin order list and dashboard, both of which preload
	// it. Reads that do not preload simply omit the field.
	Customer *User `json:"customer,omitempty" gorm:"foreignKey:UserID"`
	// Deliveries is populated only by the admin delivery read paths. The
	// storefront order read does not preload it, so buyers never see internal
	// delivery rows by accident.
	Deliveries []OrderDelivery `json:"deliveries,omitempty" gorm:"foreignKey:OrderID"`
	// PaymentStatus is the status of the most recent payment row. It is derived
	// for the admin detail view; the payment history itself stays in Payments.
	PaymentStatus string    `json:"payment_status,omitempty" gorm:"-"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type OrderItem struct {
	ID             string `json:"id" gorm:"type:uuid;primaryKey"`
	OrderID        string `json:"order_id" gorm:"type:uuid;not null;index"`
	ProductPriceID string `json:"product_price_id" gorm:"type:uuid;not null;index"`
	ProductName    string `json:"product_name" gorm:"not null"`
	DurationName   string `json:"duration_name" gorm:"not null"`
	UnitPrice      int64  `json:"unit_price" gorm:"not null"`
	Quantity       int    `json:"quantity" gorm:"not null"`
	DeviceCount    int    `json:"device_count" gorm:"not null;default:1"`
	LineTotal      int64  `json:"line_total" gorm:"not null"`
}

// Order delivery states. A row is created as pending, moved to sending while
// the mailer is called, and then committed as sent or failed. Only "sent" is
// terminal for the automatic path; an administrator may retry a failed row.
const (
	DeliveryPending = "pending"
	DeliverySending = "sending"
	DeliverySent    = "sent"
	DeliveryFailed  = "failed"
)

// OrderDelivery is the per-order-item delivery ledger. It deliberately stores
// no credentials: the service decrypts inventory credentials only in memory
// while composing the email and persists nothing but the outcome.
type OrderDelivery struct {
	ID            string     `json:"id" gorm:"type:uuid;primaryKey"`
	OrderID       string     `json:"order_id" gorm:"type:uuid;not null;index"`
	OrderItemID   string     `json:"order_item_id" gorm:"type:uuid;not null;uniqueIndex"`
	Status        string     `json:"status" gorm:"size:24;not null;default:pending;index"`
	Attempts      int        `json:"attempts" gorm:"not null;default:0"`
	ErrorCode     *string    `json:"error_code,omitempty" gorm:"size:64"`
	SentAt        *time.Time `json:"sent_at,omitempty"`
	LastAttemptAt *time.Time `json:"last_attempt_at,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	// AssignedAccounts and Replacements are read-only presentation data for the
	// admin detail view. They are filled from inventory_slots and
	// delivery_replacements and never contain credentials.
	AssignedAccounts []DeliveryAssignedAccount `json:"assigned_accounts,omitempty" gorm:"-"`
	Replacements     []DeliveryReplacement     `json:"replacements,omitempty" gorm:"-"`
}

// DeliveryAssignedAccount is the credential-free view of one account backing a
// delivered order item. A quantity above the five-user sharing limit may need
// more than one account, so the delivery exposes a list.
type DeliveryAssignedAccount struct {
	InventoryAccountID string     `json:"inventory_account_id"`
	Label              string     `json:"label"`
	Status             string     `json:"status"`
	ActivatedAt        *time.Time `json:"activated_at,omitempty"`
	AccessExpiresAt    *time.Time `json:"access_expires_at,omitempty"`
	DaysRemaining      *int       `json:"days_remaining"`
}

// DeliveryReplacement is an immutable audit trail of one account replacement.
// replacement_of points at the old slot; the old and new account ids let the
// dashboard explain what changed without reading credentials.
type DeliveryReplacement struct {
	ID                    string      `json:"id" gorm:"type:uuid;primaryKey"`
	OrderID               string      `json:"order_id" gorm:"type:uuid;not null;index"`
	OrderItemID           string      `json:"order_item_id" gorm:"type:uuid;not null;index"`
	DeliveryID            string      `json:"delivery_id" gorm:"type:uuid;not null;index"`
	ReplacementOf         string      `json:"replacement_of" gorm:"type:uuid;not null"`
	OldInventoryAccountID *string     `json:"old_inventory_account_id,omitempty" gorm:"type:uuid"`
	InventoryAccountID    string      `json:"inventory_account_id" gorm:"type:uuid;not null"`
	OldSlotIDs            StringArray `json:"-" gorm:"type:uuid[];not null;default:'{}'"`
	NewSlotIDs            StringArray `json:"-" gorm:"type:uuid[];not null;default:'{}'"`
	Reason                string      `json:"reason" gorm:"not null"`
	ComplaintApproved     bool        `json:"complaint_approved" gorm:"not null;default:false"`
	Status                string      `json:"status" gorm:"size:24;not null;default:pending;index"`
	Attempts              int         `json:"attempts" gorm:"not null;default:0"`
	ErrorCode             *string     `json:"error_code,omitempty" gorm:"size:64"`
	EmailSentAt           *time.Time  `json:"email_sent_at,omitempty"`
	ReplacedBy            *string     `json:"replaced_by,omitempty" gorm:"type:uuid"`
	CreatedAt             time.Time   `json:"created_at"`
	UpdatedAt             time.Time   `json:"updated_at"`
}

type Payment struct {
	ID                string     `json:"id" gorm:"type:uuid;primaryKey"`
	OrderID           string     `json:"order_id" gorm:"type:uuid;not null;index"`
	Provider          string     `json:"provider" gorm:"size:32;not null"`
	ProviderPaymentID string     `json:"provider_payment_id" gorm:"uniqueIndex;not null"`
	Status            string     `json:"status" gorm:"size:32;not null;index"`
	Amount            int64      `json:"amount" gorm:"not null"`
	CheckoutURL       string     `json:"checkout_url,omitempty"`
	PaidAt            *time.Time `json:"paid_at,omitempty"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
}

type VoucherType string

const (
	VoucherFixed      VoucherType = "fixed"
	VoucherPercentage VoucherType = "percentage"
)

type Voucher struct {
	ID           string      `json:"id" gorm:"type:uuid;primaryKey"`
	Code         string      `json:"code" gorm:"uniqueIndex;not null"`
	Type         VoucherType `json:"type" gorm:"size:16;not null"`
	Value        int64       `json:"value" gorm:"not null"`
	MinOrder     int64       `json:"min_order" gorm:"not null;default:0"`
	MaxDiscount  int64       `json:"max_discount" gorm:"not null;default:0"`
	UsageLimit   int         `json:"usage_limit" gorm:"not null;default:0"`
	PerUserLimit int         `json:"per_user_limit" gorm:"not null;default:0"`
	StartsAt     time.Time   `json:"starts_at" gorm:"not null"`
	EndsAt       time.Time   `json:"ends_at" gorm:"not null"`
	Active       bool        `json:"active" gorm:"not null;default:true;index"`
	CreatedAt    time.Time   `json:"created_at"`
	UpdatedAt    time.Time   `json:"updated_at"`
}

type VoucherRedemption struct {
	ID        string    `json:"id" gorm:"type:uuid;primaryKey"`
	VoucherID string    `json:"voucher_id" gorm:"type:uuid;not null;index:idx_voucher_user_order"`
	UserID    string    `json:"user_id" gorm:"type:uuid;not null;index:idx_voucher_user_order"`
	OrderID   string    `json:"order_id" gorm:"type:uuid;not null;uniqueIndex"`
	Amount    int64     `json:"amount" gorm:"not null"`
	CreatedAt time.Time `json:"created_at"`
}

type Notification struct {
	ID        string     `json:"id" gorm:"type:uuid;primaryKey"`
	UserID    string     `json:"user_id" gorm:"type:uuid;not null;index"`
	Type      string     `json:"type" gorm:"size:32;not null"`
	Title     string     `json:"title" gorm:"not null"`
	Body      string     `json:"body" gorm:"not null"`
	ReadAt    *time.Time `json:"read_at,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
}

type AuditLog struct {
	ID           string  `json:"id" gorm:"type:uuid;primaryKey"`
	ActorUserID  *string `json:"actor_user_id" gorm:"type:uuid;index"`
	Action       string  `json:"action" gorm:"size:96;not null;index"`
	ResourceType string  `json:"resource_type" gorm:"size:64;not null"`
	ResourceID   *string `json:"resource_id" gorm:"index"`
	IPAddress    string  `json:"ip_address"`
	Metadata     []byte  `json:"metadata" gorm:"type:jsonb"`
	// ActorUser is what ListAuditLogs preloads; without the association declared
	// GORM answers ErrUnsupportedRelation and the audit-log query fails.
	ActorUser *User     `json:"actor_user" gorm:"foreignKey:ActorUserID"`
	CreatedAt time.Time `json:"created_at" gorm:"index"`
}

type WebhookEvent struct {
	ID              string    `json:"id" gorm:"type:uuid;primaryKey"`
	Provider        string    `json:"provider" gorm:"size:32;not null;uniqueIndex:idx_provider_event"`
	ProviderEventID string    `json:"provider_event_id" gorm:"not null;uniqueIndex:idx_provider_event"`
	PayloadHash     string    `json:"payload_hash" gorm:"size:64;not null"`
	ProcessedAt     time.Time `json:"processed_at"`
	CreatedAt       time.Time `json:"created_at"`
}

type Testimonial struct {
	ID          string     `json:"id" gorm:"type:uuid;primaryKey"`
	UserID      string     `json:"user_id" gorm:"type:uuid;not null;index"`
	ProductID   *string    `json:"product_id,omitempty" gorm:"type:uuid;index"`
	Title       string     `json:"title" gorm:"not null"`
	Body        string     `json:"body" gorm:"not null"`
	Rating      int        `json:"rating" gorm:"not null;check:rating BETWEEN 1 AND 5"`
	Status      string     `json:"status" gorm:"size:24;not null;default:pending;index"`
	ModeratorID *string    `json:"moderator_id,omitempty" gorm:"type:uuid;index"`
	ModeratedAt *time.Time `json:"moderated_at,omitempty"`
	// Reviewer and Product are the associations the repository preloads. The
	// foreign keys are spelled out because two columns (user_id and
	// moderator_id) point at users, so GORM cannot guess which one User means.
	Reviewer  *User     `json:"reviewer,omitempty" gorm:"foreignKey:UserID"`
	Product   *Product  `json:"product,omitempty" gorm:"foreignKey:ProductID"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// PublicTestimonial is the only shape the storefront ever sees. It deliberately
// drops the user id, the moderator columns and the reviewer's email address:
// approval by an admin is consent to publish the review, not the customer's
// account details.
type PublicTestimonial struct {
	ID           string    `json:"id"`
	Title        string    `json:"title"`
	Body         string    `json:"body"`
	Rating       int       `json:"rating"`
	ReviewerName string    `json:"reviewer_name"`
	ProductName  string    `json:"product_name,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
}

type Asset struct {
	ID               string     `json:"id" gorm:"type:uuid;primaryKey"`
	UserID           string     `json:"user_id" gorm:"type:uuid;not null;index"`
	ObjectKey        string     `json:"object_key" gorm:"not null"`
	Filename         string     `json:"filename" gorm:"not null"`
	MimeType         string     `json:"mime_type" gorm:"size:128;not null"`
	SizeBytes        int64      `json:"size_bytes" gorm:"not null;check:size_bytes >= 0"`
	Status           string     `json:"status" gorm:"size:24;not null;default:pending;index"`
	PresignURL       string     `json:"presign_url,omitempty"`
	PresignExpiresAt *time.Time `json:"presign_expires_at,omitempty"`
	UploadedAt       *time.Time `json:"uploaded_at,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
}
