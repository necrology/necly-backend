package gormrepo

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/necly/services/internal/domain"
	"github.com/necly/services/internal/service"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// providerCallLease bounds how long a crashed request may leave an attempt in
// the "creating" state before another request may recover it. The lease is a
// timestamp check, not a database lock held across the provider network call.
const providerCallLease = 30 * time.Second

func (s *Store) BeginCheckout(ctx context.Context, cmd service.CheckoutCommand) (*service.CheckoutReservation, error) {
	var result *service.CheckoutReservation

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var existing domain.Order
		err := tx.Preload("Items", orderItemsByProductPrice).
			Where("user_id = ? AND idempotency_key = ?", cmd.UserID, cmd.IdempotencyKey).
			First(&existing).Error
		if err == nil {
			if existing.RequestFingerprint == nil || *existing.RequestFingerprint != cmd.Fingerprint {
				// Legacy rows without a fingerprint cannot be proven equal, so
				// they are never replayed blindly.
				return service.ErrIdempotencyConflict
			}
			attempt, attemptErr := findByKey(tx, cmd.UserID, cmd.IdempotencyKey)
			if attemptErr != nil {
				return attemptErr
			}
			payment, paymentErr := latestPaymentForOrder(tx, existing.ID)
			if paymentErr != nil {
				return paymentErr
			}
			// Payments are deliberately not preloaded into the serialized
			// order: the 201 and 200 bodies must be identical and the C-01
			// fixture does not include order.payments.
			result = &service.CheckoutReservation{
				State: service.CheckoutReplay, Order: &existing,
				Payment: payment, Attempt: attempt,
			}
			return nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("check idempotency: %w", err)
		}

		attempt, err := findByKey(tx, cmd.UserID, cmd.IdempotencyKey)
		if err != nil {
			return err
		}
		if attempt != nil {
			if attempt.RequestFingerprint != cmd.Fingerprint {
				return service.ErrIdempotencyConflict
			}
			result = &service.CheckoutReservation{State: service.CheckoutInProgress, Attempt: attempt}
			return nil
		}

		attempt = &domain.CheckoutAttempt{
			ID: uuid.NewString(), UserID: cmd.UserID, IdempotencyKey: cmd.IdempotencyKey,
			RequestFingerprint: cmd.Fingerprint, State: "started", CreatedAt: cmd.Now, UpdatedAt: cmd.Now,
		}
		created := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(attempt)
		if created.Error != nil {
			return fmt.Errorf("create checkout attempt: %w", created.Error)
		}
		if created.RowsAffected == 0 {
			// A concurrent transaction inserted the same owner/key first.
			// ON CONFLICT waits for it to commit, so this read now sees it.
			other, err := findByKey(tx, cmd.UserID, cmd.IdempotencyKey)
			if err != nil {
				return err
			}
			if other == nil {
				return fmt.Errorf("idempotency attempt disappeared")
			}
			if other.RequestFingerprint != cmd.Fingerprint {
				return service.ErrIdempotencyConflict
			}
			result = &service.CheckoutReservation{State: service.CheckoutInProgress, Attempt: other}
			return nil
		}

		voucherCode := cmd.VoucherCode
		var voucher *domain.Voucher
		if voucherCode != "" {
			var v domain.Voucher
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("code = ?", voucherCode).First(&v).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return service.ErrNotFound
				}
				return fmt.Errorf("lock voucher: %w", err)
			}
			voucher = &v
		}

		type priceInfo struct {
			domain.ProductPrice
			ProductName  string
			DurationName string
			SlotCount    int64
		}
		var prices []priceInfo
		priceIDs := make([]string, len(cmd.Items))
		for i, item := range cmd.Items {
			priceIDs[i] = item.ProductPriceID
		}
		// The slot table was aliased `is`, which is a reserved word in Postgres:
		// the query never parsed, so every checkout failed with SQLSTATE 42601
		// before any order could be reserved.
		if err := tx.Table("product_prices pp").
			Select("pp.*, p.name as product_name, pd.name as duration_name, count(sl.id) as slot_count").
			Joins("JOIN products p ON p.id = pp.product_id AND p.active = true AND p.coming_soon = FALSE").
			Joins("JOIN product_durations pd ON pd.id = pp.duration_id").
			Joins("LEFT JOIN inventory_slots sl ON sl.product_price_id = pp.id AND sl.status = 'available'").
			Where("pp.id IN ?", priceIDs).
			Where("pp.active = ?", true).
			Group("pp.id, p.name, pd.name").
			Find(&prices).Error; err != nil {
			return fmt.Errorf("load prices: %w", err)
		}
		if len(prices) != len(cmd.Items) {
			return service.ErrNotFound
		}

		var subtotal int64
		for _, item := range cmd.Items {
			var price priceInfo
			for _, p := range prices {
				if p.ID == item.ProductPriceID {
					price = p
					break
				}
			}
			if price.ID == "" || price.SlotCount < int64(item.Quantity) {
				return &service.QuantityExceedsStockError{Available: price.SlotCount, Requested: int64(item.Quantity)}
			}
			subtotal += price.Amount * int64(item.Quantity)
		}
		if cmd.ExpectedSubtotal != nil && *cmd.ExpectedSubtotal != subtotal {
			return &service.PriceChangedError{CurrentSubtotal: subtotal, Currency: "IDR"}
		}

		var discount int64
		if voucher != nil {
			used := int64(0)
			if err := tx.Model(&domain.VoucherRedemption{}).Where("voucher_id = ?", voucher.ID).Count(&used).Error; err != nil {
				return fmt.Errorf("count voucher uses: %w", err)
			}
			userUsed := int64(0)
			if err := tx.Model(&domain.VoucherRedemption{}).Where("voucher_id = ? AND user_id = ?", voucher.ID, cmd.UserID).Count(&userUsed).Error; err != nil {
				return fmt.Errorf("count user voucher uses: %w", err)
			}
			disc, err := service.CalculateVoucherDiscount(*voucher, subtotal, int(used), int(userUsed), cmd.Now)
			if err != nil {
				// An inactive, expired, exhausted or minimum-not-met voucher is
				// indistinguishable from an unknown code to the caller, per the
				// C-01 error contract: 404 not_found with no mutation.
				return service.ErrNotFound
			}
			discount = disc
		}

		// Persist the resolved voucher UUID, never the human-entered code.
		var voucherID *string
		if voucher != nil {
			voucherID = &voucher.ID
		}
		fingerprint := cmd.Fingerprint

		now := cmd.Now
		order := &domain.Order{
			ID:             uuid.NewString(),
			Number:         fmt.Sprintf("ORD-%d-%s", now.UnixMilli(), uuid.NewString()[:8]),
			UserID:         cmd.UserID,
			VoucherID:      voucherID,
			Status:         domain.OrderPending,
			Subtotal:       subtotal,
			Discount:       discount,
			Total:          subtotal - discount,
			Currency:       "IDR",
			PaymentDueAt:   cmd.PaymentDueAt,
			IdempotencyKey: cmd.IdempotencyKey,
			// Stored so a replay with a different basket is a conflict rather
			// than a silently different order.
			RequestFingerprint: &fingerprint,
			CreatedAt:          now,
			UpdatedAt:          now,
		}
		if err := tx.Create(order).Error; err != nil {
			return fmt.Errorf("create order: %w", err)
		}

		// Slots already selected for a previous item of this same order must
		// not count as "used by the customer" in the anti-reuse subquery.
		var reservedInThisOrder []string
		for _, item := range cmd.Items {
			var price priceInfo
			for _, p := range prices {
				if p.ID == item.ProductPriceID {
					price = p
					break
				}
			}
			// Reserve slots from distinct inventory accounts (max 1 slot per account per order item).
			slots, err := s.reserveDistinctSlotsTx(tx, item.ProductPriceID, cmd.UserID, item.Quantity, now, cmd.PaymentDueAt, reservedInThisOrder)
			if err != nil {
				return err
			}
			for _, slot := range slots {
				reservedInThisOrder = append(reservedInThisOrder, slot.ID)
			}
			orderItem := domain.OrderItem{
				ID:             uuid.NewString(),
				OrderID:        order.ID,
				ProductPriceID: item.ProductPriceID,
				ProductName:    price.ProductName,
				DurationName:   price.DurationName,
				UnitPrice:      price.Amount,
				Quantity:       item.Quantity,
				DeviceCount:    item.DeviceCount,
				LineTotal:      price.Amount * int64(item.Quantity),
			}
			if err := tx.Create(&orderItem).Error; err != nil {
				return fmt.Errorf("create order item: %w", err)
			}
			for _, slot := range slots {
				slot.Status = "reserved"
				slot.ReservedBy = &cmd.UserID
				slot.ReservedUntil = &cmd.PaymentDueAt
				slot.OrderItemID = &orderItem.ID
				slot.UpdatedAt = now
				if err := tx.Save(&slot).Error; err != nil {
					return fmt.Errorf("reserve slot: %w", err)
				}
			}
		}

		if voucher != nil {
			redemption := domain.VoucherRedemption{
				ID:        uuid.NewString(),
				VoucherID: voucher.ID,
				UserID:    cmd.UserID,
				OrderID:   order.ID,
				Amount:    discount,
				CreatedAt: now,
			}
			if err := tx.Create(&redemption).Error; err != nil {
				return fmt.Errorf("create redemption: %w", err)
			}
		}

		attempt.State = "reserved"
		attempt.OrderID = &order.ID
		attempt.UpdatedAt = now
		if err := tx.Save(attempt).Error; err != nil {
			return fmt.Errorf("mark attempt reserved: %w", err)
		}

		// The checkout fixture requires order.items in the response. GORM does
		// not fill the association from the per-row inserts above.
		var loaded domain.Order
		if err := tx.Preload("Items", orderItemsByProductPrice).Where("id = ?", order.ID).First(&loaded).Error; err != nil {
			return fmt.Errorf("reload order: %w", err)
		}
		result = &service.CheckoutReservation{State: service.CheckoutReserved, Order: &loaded, Attempt: attempt}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func findByKey(tx *gorm.DB, userID, idempotencyKey string) (*domain.CheckoutAttempt, error) {
	var attempt domain.CheckoutAttempt
	err := tx.Where("user_id = ? AND idempotency_key = ?", userID, idempotencyKey).First(&attempt).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load checkout attempt: %w", err)
	}
	return &attempt, nil
}

// orderItemsByProductPrice gives the checkout response a deterministic item
// order. order_items has no created_at column, so "creation order" is not
// representable; sorting by the canonical price UUID is stable across replays
// and matches the fingerprint ordering.
func orderItemsByProductPrice(db *gorm.DB) *gorm.DB {
	return db.Order("order_items.product_price_id ASC")
}

func latestPaymentForOrder(tx *gorm.DB, orderID string) (*domain.Payment, error) {
	var payment domain.Payment
	err := tx.Where("order_id = ?", orderID).Order("created_at DESC, id DESC").First(&payment).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load payment: %w", err)
	}
	return &payment, nil
}

func (s *Store) ClaimProviderCall(ctx context.Context, attemptID string, now time.Time) (bool, error) {
	staleBefore := now.Add(-providerCallLease)
	result := s.db.WithContext(ctx).Model(&domain.CheckoutAttempt{}).
		Where("id = ? AND (state IN ('reserved', 'started') OR (state = 'creating' AND updated_at < ?))", attemptID, staleBefore).
		Updates(map[string]any{"state": "creating", "updated_at": now})
	if result.Error != nil {
		return false, fmt.Errorf("claim provider call: %w", result.Error)
	}
	return result.RowsAffected == 1, nil
}

func (s *Store) SaveProviderResult(ctx context.Context, attemptID, provider, providerPaymentID, checkoutURL string, now time.Time) error {
	result := s.db.WithContext(ctx).Model(&domain.CheckoutAttempt{}).
		Where("id = ? AND state = ?", attemptID, "creating").
		Updates(map[string]any{
			"state": "provider_created", "provider": provider,
			"provider_payment_id": providerPaymentID, "checkout_url": checkoutURL, "updated_at": now,
		})
	if result.Error != nil {
		return fmt.Errorf("save provider result: %w", result.Error)
	}
	if result.RowsAffected == 1 {
		return nil
	}
	// A retry may have already recorded the same reference. Treat that as a
	// successful idempotent write, but never overwrite a different payment id.
	var attempt domain.CheckoutAttempt
	if err := s.db.WithContext(ctx).Where("id = ?", attemptID).First(&attempt).Error; err != nil {
		return fmt.Errorf("save provider result: %w", err)
	}
	if attempt.ProviderPaymentID != nil && *attempt.ProviderPaymentID == providerPaymentID {
		return nil
	}
	return fmt.Errorf("save provider result: attempt %s is in state %s", attemptID, attempt.State)
}

func (s *Store) CompleteCheckout(ctx context.Context, attemptID string, payment *domain.Payment) (*domain.Payment, error) {
	var saved *domain.Payment
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Lock the ledger row so two recovery requests for the same attempt
		// serialize instead of racing the payment check-then-insert.
		var attempt domain.CheckoutAttempt
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", attemptID).First(&attempt).Error; err != nil {
			return fmt.Errorf("load attempt: %w", err)
		}
		if attempt.OrderID == nil {
			return fmt.Errorf("attempt %s has no order", attemptID)
		}
		var order domain.Order
		if err := tx.Where("id = ?", *attempt.OrderID).First(&order).Error; err != nil {
			return fmt.Errorf("load order: %w", err)
		}

		// The unique provider_payment_id is the final guard. ON CONFLICT DO
		// NOTHING makes a concurrent recovery a no-op, and the follow-up read
		// returns the winner's row so every caller can answer with a replay.
		payment.OrderID = order.ID
		insert := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "provider_payment_id"}},
			DoNothing: true,
		}).Create(payment)
		if insert.Error != nil {
			return fmt.Errorf("create payment: %w", insert.Error)
		}
		if insert.RowsAffected == 1 {
			saved = payment
		} else {
			var existing domain.Payment
			if err := tx.Where("provider_payment_id = ?", payment.ProviderPaymentID).First(&existing).Error; err != nil {
				return fmt.Errorf("load existing payment: %w", err)
			}
			saved = &existing
		}

		attempt.State = "completed"
		attempt.OrderID = &order.ID
		attempt.Provider = &saved.Provider
		attempt.ProviderPaymentID = &saved.ProviderPaymentID
		attempt.CheckoutURL = &saved.CheckoutURL
		attempt.ErrorCode = nil
		attempt.UpdatedAt = payment.UpdatedAt
		if err := tx.Save(&attempt).Error; err != nil {
			return fmt.Errorf("complete attempt: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return saved, nil
}

func (s *Store) FailCheckout(ctx context.Context, attemptID, errorCode string, now time.Time) error {
	return s.db.WithContext(ctx).Model(&domain.CheckoutAttempt{}).
		Where("id = ? AND state IN ('started', 'reserved', 'creating')", attemptID).
		Updates(map[string]any{"state": "failed", "error_code": errorCode, "updated_at": now}).Error
}

func (s *Store) GetCheckoutProgress(ctx context.Context, userID, idempotencyKey string) (*service.CheckoutProgress, error) {
	attempt, err := findByKey(s.db.WithContext(ctx), userID, idempotencyKey)
	if err != nil {
		return nil, err
	}
	var order domain.Order
	err = s.db.WithContext(ctx).Preload("Items", orderItemsByProductPrice).
		Where("user_id = ? AND idempotency_key = ?", userID, idempotencyKey).
		First(&order).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return &service.CheckoutProgress{Attempt: attempt}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load checkout order: %w", err)
	}
	payment, err := latestPaymentForOrder(s.db.WithContext(ctx), order.ID)
	if err != nil {
		return nil, err
	}
	return &service.CheckoutProgress{Order: &order, Payment: payment, Attempt: attempt}, nil
}

// CancelAndRelease releases inventory exactly once and only while the order is
// still waiting for payment. The order row is locked before the status/payment
// checks, and the cancellation is an atomic conditional update, so an admin or
// webhook that commits `paid` concurrently can never be overwritten.
func (s *Store) CancelAndRelease(ctx context.Context, orderID string, now time.Time) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var order domain.Order
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", orderID).First(&order).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("find order: %w", err)
		}
		if order.Status != domain.OrderPending {
			return nil
		}
		var payments int64
		if err := tx.Model(&domain.Payment{}).Where("order_id = ?", orderID).Count(&payments).Error; err != nil {
			return fmt.Errorf("count payments: %w", err)
		}
		if payments > 0 {
			// A payment was persisted; never cancel it because a later retry or
			// provider timeout failed.
			return nil
		}
		cancelled := tx.Model(&domain.Order{}).
			Where("id = ? AND status = ?", orderID, domain.OrderPending).
			Updates(map[string]any{"status": domain.OrderCancelled, "updated_at": now})
		if cancelled.Error != nil {
			return fmt.Errorf("cancel order: %w", cancelled.Error)
		}
		if cancelled.RowsAffected != 1 {
			// A concurrent transaction changed the status after our locked
			// read. Do not release stock for an order we did not cancel.
			return nil
		}
		if err := tx.Model(&domain.InventorySlot{}).
			Where("order_item_id IN (SELECT id FROM order_items WHERE order_id = ?)", orderID).
			Updates(map[string]any{
				"status":         "available",
				"reserved_by":    nil,
				"reserved_until": nil,
				"order_item_id":  nil,
				"updated_at":     now,
			}).Error; err != nil {
			return fmt.Errorf("release slots: %w", err)
		}
		return nil
	})
}

// activeOrderStatusForSubscription lists order statuses that represent an
// active subscription. Only these statuses block a new checkout for the same
// product. This mirrors accessRevocationApprovedOrderStatus in
// access_revocation.go to keep the definition of "active" consistent.
// Includes pending_payment and paid to enforce 1-account-1x rule across the
// entire order lifecycle. Cancelled/expired do NOT block (baris 136).
var activeOrderStatusForSubscription = []domain.OrderStatus{
	domain.OrderPending, domain.OrderPaid, domain.OrderProcessing, domain.OrderShipped, domain.OrderDelivered, domain.OrderCompleted,
}

// UserHasSentDeliveryForProduct checks if the user already has a delivery
// with status 'sent' for the given product, where the order is in an active
// status. This implements the business rule: one account Necly = one purchase
// per product. Only deliveries with status 'sent' AND an active order status
// count; cancelled/refunded/expired orders do NOT block a new checkout.
func (s *Store) UserHasSentDeliveryForProduct(ctx context.Context, userID, productID string) (bool, error) {
	var count int64
	err := s.db.WithContext(ctx).Table("order_deliveries d").
		Joins("JOIN order_items oi ON oi.id = d.order_item_id").
		Joins("JOIN orders o ON o.id = oi.order_id").
		Joins("JOIN product_prices pp ON pp.id = oi.product_price_id").
		Where("o.user_id = ? AND pp.product_id = ? AND d.status = ? AND o.status IN ?", userID, productID, domain.DeliverySent, activeOrderStatusForSubscription).
		Count(&count).Error
	if err != nil {
		return false, fmt.Errorf("check user sent delivery: %w", err)
	}
	return count > 0, nil
}

// UserHasActiveOrderForProduct checks if the user already has an active order
// for the given product. An active order is one with status in
// activeOrderStatusForSubscription (processing, shipped, delivered, completed).
// This enforces the 1-account-1x rule across the entire order lifecycle,
// not just after delivery is sent.
// If idempotencyKey is non-empty, orders with that key are excluded from
// the check (to allow idempotent retries of the same checkout).
func (s *Store) UserHasActiveOrderForProduct(ctx context.Context, userID, productID, idempotencyKey string) (bool, error) {
	var count int64
	query := s.db.WithContext(ctx).Table("order_items oi").
		Joins("JOIN orders o ON o.id = oi.order_id").
		Joins("JOIN product_prices pp ON pp.id = oi.product_price_id").
		Where("o.user_id = ? AND pp.product_id = ? AND o.status IN ?", userID, productID, activeOrderStatusForSubscription)
	if idempotencyKey != "" {
		query = query.Where("o.idempotency_key != ?", idempotencyKey)
	}
	err := query.Count(&count).Error
	if err != nil {
		return false, fmt.Errorf("check user active order: %w", err)
	}
	return count > 0, nil
}

// GetProductIDsByPriceIDs returns a map of priceID -> productID for the given price IDs.
func (s *Store) GetProductIDsByPriceIDs(ctx context.Context, priceIDs []string) (map[string]string, error) {
	if len(priceIDs) == 0 {
		return map[string]string{}, nil
	}
	type priceProduct struct {
		ID        string
		ProductID string
	}
	var prices []priceProduct
	err := s.db.WithContext(ctx).Model(&domain.ProductPrice{}).
		Select("id, product_id").
		Where("id IN ?", priceIDs).
		Scan(&prices).Error
	if err != nil {
		return nil, fmt.Errorf("load product prices: %w", err)
	}
	result := make(map[string]string, len(prices))
	for _, p := range prices {
		result[p.ID] = p.ProductID
	}
	return result, nil
}

// FindDistinctAvailableAccounts returns the number of distinct inventory
// accounts that have available slots for the given product price and have
// not been used by this customer for the same product.
func (s *Store) FindDistinctAvailableAccounts(ctx context.Context, productPriceID, userID string, quantity int) (int64, error) {
	// First get the product ID for the price
	var productID string
	err := s.db.WithContext(ctx).Model(&domain.ProductPrice{}).
		Select("product_id").
		Where("id = ?", productPriceID).
		Scan(&productID).Error
	if err != nil {
		return 0, fmt.Errorf("load product id: %w", err)
	}
	if productID == "" {
		return 0, service.ErrNotFound
	}

	// NEC-256: an account is "used" by this customer for this product when any
	// live slot is owned or reserved by them. Do not require a sent delivery:
	// a pending/processing order already occupies that physical account.
	notExistsSQL := "NOT EXISTS (" +
		"SELECT 1 FROM inventory_slots s2 " +
		"JOIN order_items oi2 ON oi2.id = s2.order_item_id " +
		"JOIN orders o2 ON o2.id = oi2.order_id " +
		"JOIN product_prices pp2 ON pp2.id = oi2.product_price_id " +
		"WHERE s2.inventory_account_id = sl.inventory_account_id " +
		"AND s2.status <> 'released' " +
		"AND (o2.user_id = ? OR s2.reserved_by = ?) " +
		"AND o2.status NOT IN ('cancelled', 'refunded', 'expired') " +
		"AND pp2.product_id = ?" +
		")"

	// Count distinct inventory accounts that:
	// 1. Have available slots for this product_price_id
	// 2. Are active and not expired
	// 3. Have not been used or reserved by this customer for this product
	var count int64
	err = s.db.WithContext(ctx).Table("inventory_slots sl").
		Select("COUNT(DISTINCT sl.inventory_account_id)").
		Joins("JOIN inventory_accounts ia ON ia.id = sl.inventory_account_id").
		Where("sl.product_price_id = ? AND sl.status = ?", productPriceID, "available").
		Where("ia.status = ? AND (ia.expires_at IS NULL OR ia.expires_at > ?)", "active", time.Now().UTC()).
		Where(notExistsSQL, userID, userID, productID).
		Scan(&count).Error
	if err != nil {
		return 0, fmt.Errorf("count distinct available accounts: %w", err)
	}
	return count, nil
}

// reserveDistinctSlotsTx reserves slots from distinct inventory accounts for
// the given order item. Each account contributes at most one slot.
// This is the core implementation of the business rule: qty N requires N different accounts.
func (s *Store) reserveDistinctSlotsTx(tx *gorm.DB, productPriceID, userID string, quantity int, now, paymentDueAt time.Time, excludeSlotIDs []string) ([]domain.InventorySlot, error) {
	// First get the product ID for the price
	var productID string
	err := tx.Model(&domain.ProductPrice{}).
		Select("product_id").
		Where("id = ?", productPriceID).
		Scan(&productID).Error
	if err != nil {
		return nil, fmt.Errorf("load product id: %w", err)
	}
	if productID == "" {
		return nil, service.ErrNotFound
	}

	// NEC-256: an account is "used" by this customer for this product when any
	// live slot is owned or reserved by them. Do not require a sent delivery:
	// a pending/processing order already occupies that physical account.
	notExistsSQL := "NOT EXISTS (" +
		"SELECT 1 FROM inventory_slots s2 " +
		"JOIN order_items oi2 ON oi2.id = s2.order_item_id " +
		"JOIN orders o2 ON o2.id = oi2.order_id " +
		"JOIN product_prices pp2 ON pp2.id = oi2.product_price_id " +
		"WHERE s2.inventory_account_id = sl.inventory_account_id " +
		"AND s2.status <> 'released' " +
		"AND (o2.user_id = ? OR s2.reserved_by = ?) " +
		"AND o2.status NOT IN ('cancelled', 'refunded', 'expired') " +
		"AND pp2.product_id = ?" +
		")"

	notExistsArgs := []any{userID, userID, productID}
	if len(excludeSlotIDs) > 0 {
		notExistsSQL = strings.TrimSuffix(notExistsSQL, ")") + " AND s2.id NOT IN ?)"
		notExistsArgs = append(notExistsArgs, excludeSlotIDs)
	}

	// NEC-256 race guard: lock every candidate account in a deterministic order
	// before reading slots. Without this, two concurrent checkouts for the same
	// customer could each lock a different empty slot on the same account and
	// both observe the account as unused (the anti-reuse subquery only sees
	// committed rows). Serialising on the account rows makes the check atomic.
	var candidateAccounts []domain.InventoryAccount
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Table("inventory_accounts AS ia").
		Joins("JOIN product_prices pp ON pp.product_id = ia.product_id AND pp.id = ?", productPriceID).
		Where("ia.status = ? AND (ia.expires_at IS NULL OR ia.expires_at > ?)", "active", now).
		Order("ia.id ASC").
		Find(&candidateAccounts).Error; err != nil {
		return nil, fmt.Errorf("lock candidate inventory accounts: %w", err)
	}

	// Find available slots from distinct accounts that haven't been used by this customer
	var slots []domain.InventorySlot
	err = tx.Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).
		Table("inventory_slots sl").
		Select("sl.*").
		Joins("JOIN inventory_accounts ia ON ia.id = sl.inventory_account_id").
		Where("sl.product_price_id = ? AND sl.status = ?", productPriceID, "available").
		Where("ia.status = ? AND (ia.expires_at IS NULL OR ia.expires_at > ?)", "active", now).
		Where(notExistsSQL, notExistsArgs...).
		Order("sl.inventory_account_id, sl.created_at").
		Limit(quantity * 5). // Fetch more than needed to allow distinct account filtering in Go
		Find(&slots).Error
	if err != nil {
		return nil, fmt.Errorf("find available slots: %w", err)
	}

	// Filter to get at most 1 slot per distinct inventory_account_id
	seenAccounts := make(map[string]bool)
	distinctSlots := make([]domain.InventorySlot, 0, quantity)
	for _, slot := range slots {
		if !seenAccounts[slot.InventoryAccountID] {
			seenAccounts[slot.InventoryAccountID] = true
			distinctSlots = append(distinctSlots, slot)
			if len(distinctSlots) == quantity {
				break
			}
		}
	}

	if len(distinctSlots) < quantity {
		return nil, &service.InsufficientDistinctAccountsError{
			Available: int64(len(distinctSlots)),
			Requested: int64(quantity),
		}
	}

	return distinctSlots, nil
}

// ReserveDistinctSlots is the public interface method that wraps the transaction.
func (s *Store) ReserveDistinctSlots(ctx context.Context, cmd service.CheckoutCommand, orderItem *domain.OrderItem, productPriceID, userID string, quantity int, now, paymentDueAt time.Time) ([]domain.InventorySlot, error) {
	var slots []domain.InventorySlot
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		slots, err = s.reserveDistinctSlotsTx(tx, productPriceID, userID, quantity, now, paymentDueAt, nil)
		return err
	})
	return slots, err
}
