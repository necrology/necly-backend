package gormrepo

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/necly/services/internal/domain"
	"github.com/necly/services/internal/service"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// This file holds the NEC-89 Fase 2 delivery allocation rules:
//
//   - one account serves at most five users (hard cap), and sharing_limit can
//     only lower that number;
//   - a buyer must not receive the same account twice for the same product
//     while another unused account is available;
//   - selecting, moving and replacing accounts all happen under row locks so
//     two admins cannot oversubscribe an account;
//   - the access window is per buyer slot, not the account expiry.
//   - NEC-256: qty N requires N distinct inventory accounts. One customer = one
//     physical account. Buying more than 1 = use different accounts per stock.

// effectiveSharingLimit applies the five-user product rule on top of the stored
// sharing_limit. Legacy accounts above five keep their existing rows but cannot
// receive new assignments.
func effectiveSharingLimit(account domain.InventoryAccount) int {
	limit := account.SharingLimit
	if limit > service.MaxSharingLimit {
		limit = service.MaxSharingLimit
	}
	if limit < 1 {
		limit = 1
	}
	return limit
}

type accountUsage struct {
	Rows  int64
	Users int64
}

type deliveryItemMeta struct {
	ProductID    string
	DurationDays int
}

func (s *Store) deliveryItemMetaTx(tx *gorm.DB, productPriceID string) (deliveryItemMeta, error) {
	var meta deliveryItemMeta
	if err := tx.Table("product_prices AS pp").
		Select("pp.product_id, COALESCE(pd.days, 0) AS duration_days").
		Joins("JOIN product_durations pd ON pd.id = pp.duration_id").
		Where("pp.id = ?", productPriceID).
		Scan(&meta).Error; err != nil {
		return meta, fmt.Errorf("load order item product: %w", err)
	}
	return meta, nil
}

// accountUsageTx counts active seat rows and distinct buyers. Released rows are
// historical audit data and no longer consume the account's capacity.
func accountUsageTx(tx *gorm.DB, accountID string) (accountUsage, error) {
	var row struct {
		Rows  int64
		Users int64
	}
	if err := tx.Table("inventory_slots AS s").
		Select(`COUNT(*) AS rows,
			COUNT(DISTINCT COALESCE(o.user_id, s.reserved_by))
				FILTER (WHERE COALESCE(o.user_id, s.reserved_by) IS NOT NULL) AS users`).
		Joins("LEFT JOIN order_items oi ON oi.id = s.order_item_id").
		Joins("LEFT JOIN orders o ON o.id = oi.order_id").
		Where("s.inventory_account_id = ? AND s.status <> ?", accountID, "released").
		Scan(&row).Error; err != nil {
		return accountUsage{}, fmt.Errorf("count account usage: %w", err)
	}
	return accountUsage{Rows: row.Rows, Users: row.Users}, nil
}

// accountUsageExcludingItemTx removes the current order item's rows from the
// count. Assigning to the same account is then a no-op instead of adding the
// item's quantity a second time.
func accountUsageExcludingItemTx(tx *gorm.DB, accountID, orderItemID string) (accountUsage, error) {
	var row struct {
		Rows  int64
		Users int64
	}
	if err := tx.Table("inventory_slots AS s").
		Select(`COUNT(*) AS rows,
			COUNT(DISTINCT COALESCE(o.user_id, s.reserved_by))
				FILTER (WHERE COALESCE(o.user_id, s.reserved_by) IS NOT NULL) AS users`).
		Joins("LEFT JOIN order_items oi ON oi.id = s.order_item_id").
		Joins("LEFT JOIN orders o ON o.id = oi.order_id").
		Where("s.inventory_account_id = ? AND s.status <> ? AND (s.order_item_id IS NULL OR s.order_item_id <> ?)",
			accountID, "released", orderItemID).
		Scan(&row).Error; err != nil {
		return accountUsage{}, fmt.Errorf("count account usage excluding item: %w", err)
	}
	return accountUsage{Rows: row.Rows, Users: row.Users}, nil
}

// accountUserAssignedTx reports whether userID already occupies a live row on
// the account, optionally excluding the current order item. A repeat buyer does
// not consume another unique-user seat, but the row cap still applies.
func accountUserAssignedTx(tx *gorm.DB, accountID, userID, excludeOrderItemID string) (bool, error) {
	var count int64
	query := tx.Table("inventory_slots AS s").
		Joins("LEFT JOIN order_items oi ON oi.id = s.order_item_id").
		Joins("LEFT JOIN orders o ON o.id = oi.order_id").
		Where("s.inventory_account_id = ? AND s.status <> ? AND COALESCE(o.user_id, s.reserved_by) = ?",
			accountID, "released", userID)
	if excludeOrderItemID != "" {
		query = query.Where("(s.order_item_id IS NULL OR s.order_item_id <> ?)", excludeOrderItemID)
	}
	if err := query.Count(&count).Error; err != nil {
		return false, fmt.Errorf("count account user rows: %w", err)
	}
	return count > 0, nil
}

// accountUsedByCustomerTx answers "has this buyer already been allocated this
// account for this product?". NEC-256 makes this the primary anti-reuse guard:
// any live slot (reserved or assigned, not just a sent delivery) owned or
// reserved by the customer counts. Released audit rows are excluded, and the
// current order is excluded so retrying the same assignment is a no-op.
func accountUsedByCustomerTx(tx *gorm.DB, accountID, userID, productID, excludeOrderID string) (bool, error) {
	var count int64
	if err := tx.Table("inventory_slots AS s").
		Joins("JOIN order_items oi ON oi.id = s.order_item_id").
		Joins("JOIN orders o ON o.id = oi.order_id").
		Joins("JOIN product_prices pp ON pp.id = oi.product_price_id").
		Where("s.inventory_account_id = ? AND s.status <> ? AND (o.user_id = ? OR s.reserved_by = ?) "+
			"AND pp.product_id = ? AND o.id <> ? AND o.status NOT IN ?",
			accountID, "released", userID, userID, productID, excludeOrderID,
			[]domain.OrderStatus{domain.OrderCancelled, domain.OrderRefunded, domain.OrderExpired}).
		Count(&count).Error; err != nil {
		return false, fmt.Errorf("check account reuse: %w", err)
	}
	return count > 0, nil
}

func lockAccountTx(tx *gorm.DB, accountID string) (*domain.InventoryAccount, error) {
	var account domain.InventoryAccount
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", accountID).First(&account).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, service.ErrInventoryAccountUnavailable
		}
		return nil, fmt.Errorf("load inventory account: %w", err)
	}
	return &account, nil
}

func isAccountSellable(account domain.InventoryAccount, now time.Time) bool {
	return account.Status == "active" && (account.ExpiresAt == nil || account.ExpiresAt.After(now))
}

// findUnusedAccountTx locks every active candidate for the product in a stable
// order and returns the first one that can absorb the item without exceeding
// the five-user cap. exclude accounts are still locked (for deterministic lock
// order) but are skipped; replacement uses this to avoid the current account.
func (s *Store) findUnusedAccountTx(tx *gorm.DB, productID, userID, excludeOrderID, orderItemID string, quantity int, now time.Time, exclude map[string]bool) (string, error) {
	var accounts []domain.InventoryAccount
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("product_id = ? AND status = ? AND (expires_at IS NULL OR expires_at > ?)", productID, "active", now).
		Order("created_at ASC, id ASC").
		Find(&accounts).Error; err != nil {
		return "", fmt.Errorf("load candidate accounts: %w", err)
	}
	for _, account := range accounts {
		if exclude[account.ID] {
			continue
		}
		limit := effectiveSharingLimit(account)
		if quantity > limit {
			continue
		}
		usage, err := accountUsageExcludingItemTx(tx, account.ID, orderItemID)
		if err != nil {
			return "", err
		}
		if usage.Rows+int64(quantity) > int64(limit) {
			continue
		}
		// The row cap already enforces five users, but keep the explicit unique
		// user check for legacy data and for clarity. A repeat buyer adds rows
		// without consuming another user seat.
		buyerAssigned, err := accountUserAssignedTx(tx, account.ID, userID, orderItemID)
		if err != nil {
			return "", err
		}
		addedUsers := int64(0)
		if !buyerAssigned {
			addedUsers = 1
		}
		if usage.Users+addedUsers > int64(service.MaxSharingLimit) {
			continue
		}
		used, err := accountUsedByCustomerTx(tx, account.ID, userID, productID, excludeOrderID)
		if err != nil {
			return "", err
		}
		if used {
			continue
		}
		return account.ID, nil
	}
	return "", nil
}

// findDistinctUnusedAccountsTx finds 'quantity' distinct unused accounts for the
// given product and user. Each account can contribute at most 1 slot.
// Returns the list of account IDs, or error if not enough distinct accounts.
func (s *Store) findDistinctUnusedAccountsTx(tx *gorm.DB, productID, userID, excludeOrderID, orderItemID string, quantity int, now time.Time, exclude map[string]bool) ([]string, error) {
	var accounts []domain.InventoryAccount
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("product_id = ? AND status = ? AND (expires_at IS NULL OR expires_at > ?)", productID, "active", now).
		Order("created_at ASC, id ASC").
		Find(&accounts).Error; err != nil {
		return nil, fmt.Errorf("load candidate accounts: %w", err)
	}

	var chosen []string
	for _, account := range accounts {
		if exclude[account.ID] {
			continue
		}
		limit := effectiveSharingLimit(account)
		if 1 > limit { // Each account contributes at most 1 slot
			continue
		}
		usage, err := accountUsageExcludingItemTx(tx, account.ID, orderItemID)
		if err != nil {
			return nil, err
		}
		if usage.Rows+1 > int64(limit) {
			continue
		}
		buyerAssigned, err := accountUserAssignedTx(tx, account.ID, userID, orderItemID)
		if err != nil {
			return nil, err
		}
		addedUsers := int64(0)
		if !buyerAssigned {
			addedUsers = 1
		}
		if usage.Users+addedUsers > int64(service.MaxSharingLimit) {
			continue
		}
		used, err := accountUsedByCustomerTx(tx, account.ID, userID, productID, excludeOrderID)
		if err != nil {
			return nil, err
		}
		if used {
			continue
		}
		chosen = append(chosen, account.ID)
		if len(chosen) == quantity {
			break
		}
	}

	if len(chosen) < quantity {
		return nil, &service.InsufficientDistinctAccountsError{
			Available: int64(len(chosen)),
			Requested: int64(quantity),
		}
	}
	return chosen, nil
}

// deliveryAllocationError keeps the delivery ledger's historical
// ErrNoAlternativeAccount contract when the distinct-account allocator runs
// out of unused accounts. Checkout keeps the richer
// InsufficientDistinctAccountsError with available/requested counts.
func deliveryAllocationError(err error) error {
	var insufficient *service.InsufficientDistinctAccountsError
	if errors.As(err, &insufficient) {
		return service.ErrNoAlternativeAccount
	}
	return err
}

func (s *Store) loadDeliveryContextTx(tx *gorm.DB, orderID, deliveryID string) (*domain.Order, *domain.OrderDelivery, *domain.OrderItem, deliveryItemMeta, []domain.InventorySlot, error) {
	var order domain.Order
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", orderID).First(&order).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil, nil, deliveryItemMeta{}, nil, service.ErrNotFound
		}
		return nil, nil, nil, deliveryItemMeta{}, nil, fmt.Errorf("load order: %w", err)
	}
	var delivery domain.OrderDelivery
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("id = ? AND order_id = ?", deliveryID, order.ID).First(&delivery).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil, nil, deliveryItemMeta{}, nil, service.ErrDeliveryNotFound
		}
		return nil, nil, nil, deliveryItemMeta{}, nil, fmt.Errorf("load order delivery: %w", err)
	}
	var item domain.OrderItem
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("id = ? AND order_id = ?", delivery.OrderItemID, order.ID).First(&item).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil, nil, deliveryItemMeta{}, nil, service.ErrDeliveryNotFound
		}
		return nil, nil, nil, deliveryItemMeta{}, nil, fmt.Errorf("load order item: %w", err)
	}
	meta, err := s.deliveryItemMetaTx(tx, item.ProductPriceID)
	if err != nil {
		return nil, nil, nil, deliveryItemMeta{}, nil, err
	}
	var slots []domain.InventorySlot
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("order_item_id = ? AND status <> ?", item.ID, "released").
		Order("id ASC").Find(&slots).Error; err != nil {
		return nil, nil, nil, deliveryItemMeta{}, nil, fmt.Errorf("load item slots: %w", err)
	}
	return &order, &delivery, &item, meta, slots, nil
}

// PrepareDeliveryAssignment is the automatic selection path used right before
// the first email. It keeps the current assignment when every account is still
// active, not reused and has room; otherwise it moves the item's slots to
// distinct fresh accounts (NEC-256: qty N requires N different accounts).
func (s *Store) PrepareDeliveryAssignment(ctx context.Context, orderID, orderItemID string, now time.Time) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var order domain.Order
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", orderID).First(&order).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return service.ErrNotFound
			}
			return fmt.Errorf("load order: %w", err)
		}
		var item domain.OrderItem
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND order_id = ?", orderItemID, order.ID).First(&item).Error; err != nil {
			return service.ErrDeliveryNotFound
		}
		meta, err := s.deliveryItemMetaTx(tx, item.ProductPriceID)
		if err != nil {
			return err
		}
		var slots []domain.InventorySlot
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("order_item_id = ? AND status <> ?", item.ID, "released").
			Order("id ASC").Find(&slots).Error; err != nil {
			return fmt.Errorf("load item slots: %w", err)
		}
		if len(slots) < item.Quantity {
			return service.ErrOutOfStock
		}

		// Lock every account currently backing the item before validating it.
		accountIDs := make([]string, 0, len(slots))
		seen := make(map[string]bool, len(slots))
		for _, slot := range slots {
			if !seen[slot.InventoryAccountID] {
				seen[slot.InventoryAccountID] = true
				accountIDs = append(accountIDs, slot.InventoryAccountID)
			}
		}
		sort.Strings(accountIDs)
		currentAssignmentsValid := true
		for _, accountID := range accountIDs {
			account, err := lockAccountTx(tx, accountID)
			if err != nil {
				currentAssignmentsValid = false
				break
			}
			if !isAccountSellable(*account, now) {
				currentAssignmentsValid = false
				break
			}
			used, err := accountUsedByCustomerTx(tx, account.ID, order.UserID, meta.ProductID, order.ID)
			if err != nil {
				return err
			}
			if used {
				currentAssignmentsValid = false
				break
			}
			usage, err := accountUsageTx(tx, account.ID)
			if err != nil {
				return err
			}
			if usage.Rows > int64(effectiveSharingLimit(*account)) ||
				usage.Users > int64(service.MaxSharingLimit) {
				currentAssignmentsValid = false
				break
			}
		}
		// NEC-256: Also validate that we have enough distinct accounts for the quantity
		if currentAssignmentsValid && len(accountIDs) < item.Quantity {
			currentAssignmentsValid = false
		}
		if currentAssignmentsValid {
			return nil
		}

		// Find distinct unused accounts for each slot
		chosenAccounts, err := s.findDistinctUnusedAccountsTx(tx, meta.ProductID, order.UserID, order.ID, item.ID, item.Quantity, now, nil)
		if err != nil {
			return deliveryAllocationError(err)
		}

		// Assign each slot to a different account
		for i, slot := range slots {
			if i >= len(chosenAccounts) {
				break
			}
			if err := tx.Model(&domain.InventorySlot{}).
				Where("id = ?", slot.ID).
				Updates(map[string]any{"inventory_account_id": chosenAccounts[i], "updated_at": now}).Error; err != nil {
				return fmt.Errorf("move delivery slot %s: %w", slot.ID, err)
			}
		}
		return nil
	})
}

// AssignDeliveryAccount handles the explicit admin choice. It validates the
// target under locks, enforces the anti-reuse rule and moves every slot of the
// item in one transaction. NEC-256: if quantity > 1, the admin's chosen account
// gets the first slot, and additional distinct accounts are auto-selected for
// remaining slots.
func (s *Store) AssignDeliveryAccount(ctx context.Context, orderID, deliveryID, accountID string, now time.Time) (*domain.OrderDelivery, error) {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		order, delivery, item, meta, slots, err := s.loadDeliveryContextTx(tx, orderID, deliveryID)
		if err != nil {
			return err
		}
		if !service.IsDeliveryApprovedStatus(order.Status) {
			return service.ErrOrderNotApproved
		}
		if delivery.Status == domain.DeliverySent {
			return service.ErrDeliveryAlreadySent
		}
		if len(slots) < item.Quantity {
			return service.ErrOutOfStock
		}

		account, err := lockAccountTx(tx, accountID)
		if err != nil {
			return err
		}
		if account.ProductID != meta.ProductID {
			return service.ErrInventoryAccountMismatch
		}
		if !isAccountSellable(*account, now) {
			return service.ErrInventoryAccountUnavailable
		}
		used, err := accountUsedByCustomerTx(tx, account.ID, order.UserID, meta.ProductID, order.ID)
		if err != nil {
			return err
		}
		if used {
			alternative, err := s.findUnusedAccountTx(tx, meta.ProductID, order.UserID, order.ID, item.ID, item.Quantity, now, map[string]bool{account.ID: true})
			if err != nil {
				return err
			}
			if alternative != "" {
				return service.ErrAccountUsedByCustomer
			}
			return service.ErrNoAlternativeAccount
		}
		usage, err := accountUsageExcludingItemTx(tx, account.ID, item.ID)
		if err != nil {
			return err
		}
		buyerAssigned, err := accountUserAssignedTx(tx, account.ID, order.UserID, item.ID)
		if err != nil {
			return err
		}
		// NEC-256: The chosen account can only take 1 slot if quantity > 1
		firstSlotQuantity := 1
		if item.Quantity == 1 {
			firstSlotQuantity = 1
		}
		addedUsers := int64(0)
		if !buyerAssigned {
			addedUsers = 1
		}
		if usage.Rows+int64(firstSlotQuantity) > int64(effectiveSharingLimit(*account)) ||
			usage.Users+addedUsers > int64(service.MaxSharingLimit) {
			return service.ErrDeliveryAccountFull
		}

		// Assign first slot to the chosen account
		if err := tx.Model(&domain.InventorySlot{}).
			Where("id = ?", slots[0].ID).
			Updates(map[string]any{"inventory_account_id": account.ID, "updated_at": now}).Error; err != nil {
			return fmt.Errorf("assign first delivery slot: %w", err)
		}

		// If quantity > 1, find additional distinct accounts for remaining slots
		if item.Quantity > 1 {
			exclude := map[string]bool{account.ID: true}
			additionalAccounts, err := s.findDistinctUnusedAccountsTx(tx, meta.ProductID, order.UserID, order.ID, item.ID, item.Quantity-1, now, exclude)
			if err != nil {
				return deliveryAllocationError(err)
			}
			// Assign remaining slots to additional accounts
			for i := 1; i < item.Quantity; i++ {
				if i-1 >= len(additionalAccounts) {
					break
				}
				if err := tx.Model(&domain.InventorySlot{}).
					Where("id = ?", slots[i].ID).
					Updates(map[string]any{"inventory_account_id": additionalAccounts[i-1], "updated_at": now}).Error; err != nil {
					return fmt.Errorf("assign additional delivery slot %s: %w", slots[i].ID, err)
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.GetOrderDelivery(ctx, orderID, deliveryID)
}

// ReplaceDeliveryAccount releases expired (or complaint-approved) slots and
// provisions fresh reserved slots on distinct accounts. The audit row is written
// in the same transaction as the move; the caller sends the email afterwards.
// NEC-256: qty N requires N distinct accounts for replacement as well.
func (s *Store) ReplaceDeliveryAccount(ctx context.Context, orderID, deliveryID, accountID, reason string, complaintApproved bool, actorUserID string, now time.Time) (*domain.DeliveryReplacement, error) {
	var replacement *domain.DeliveryReplacement
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		order, delivery, item, meta, slots, err := s.loadDeliveryContextTx(tx, orderID, deliveryID)
		if err != nil {
			return err
		}
		if delivery.Status != domain.DeliverySent {
			return service.ErrDeliveryNotSent
		}
		if len(slots) == 0 {
			return service.ErrDeliveryNotSent
		}
		if meta.DurationDays <= 0 {
			return service.ErrDeliveryDurationUnavailable
		}

		account, err := lockAccountTx(tx, accountID)
		if err != nil {
			return err
		}
		if account.ProductID != meta.ProductID {
			return service.ErrInventoryAccountMismatch
		}
		if !isAccountSellable(*account, now) {
			return service.ErrInventoryAccountUnavailable
		}

		oldAccountIDs := make(map[string]bool, len(slots))
		oldSlotIDs := make(domain.StringArray, 0, len(slots))
		unexpired := false
		for _, slot := range slots {
			oldAccountIDs[slot.InventoryAccountID] = true
			oldSlotIDs = append(oldSlotIDs, slot.ID)
			if slot.AccessExpiresAt == nil || slot.AccessExpiresAt.After(now) {
				unexpired = true
			}
		}
		if oldAccountIDs[account.ID] {
			return service.ErrAccountNotChanged
		}
		if unexpired && !complaintApproved {
			return service.ErrAccountNotExpired
		}

		used, err := accountUsedByCustomerTx(tx, account.ID, order.UserID, meta.ProductID, order.ID)
		if err != nil {
			return err
		}
		if used {
			alternative, err := s.findUnusedAccountTx(tx, meta.ProductID, order.UserID, order.ID, item.ID, item.Quantity, now, oldAccountIDs)
			if err != nil {
				return err
			}
			if alternative != "" {
				return service.ErrAccountUsedByCustomer
			}
			return service.ErrNoAlternativeAccount
		}
		usage, err := accountUsageExcludingItemTx(tx, account.ID, item.ID)
		if err != nil {
			return err
		}
		buyerAssigned, err := accountUserAssignedTx(tx, account.ID, order.UserID, item.ID)
		if err != nil {
			return err
		}
		// NEC-256: The chosen account can only take 1 slot if quantity > 1
		firstSlotQuantity := 1
		addedUsers := int64(0)
		if !buyerAssigned {
			addedUsers = 1
		}
		if usage.Rows+int64(firstSlotQuantity) > int64(effectiveSharingLimit(*account)) ||
			usage.Users+addedUsers > int64(service.MaxSharingLimit) {
			return service.ErrDeliveryAccountFull
		}

		if err := tx.Model(&domain.InventorySlot{}).
			Where("order_item_id = ? AND status <> ?", item.ID, "released").
			Updates(map[string]any{
				"status":         "released",
				"reserved_by":    nil,
				"reserved_until": nil,
				"order_item_id":  nil,
				"updated_at":     now,
			}).Error; err != nil {
			return fmt.Errorf("release old slots: %w", err)
		}

		expiresAt := now.AddDate(0, 0, meta.DurationDays)

		// NEC-256: Create new slots on distinct accounts
		// First slot on the chosen account, remaining on additional distinct accounts
		var newAccounts []string
		if item.Quantity > 1 {
			exclude := map[string]bool{account.ID: true}
			// Also exclude old accounts to avoid reuse
			for oldAccID := range oldAccountIDs {
				exclude[oldAccID] = true
			}
			additionalAccounts, err := s.findDistinctUnusedAccountsTx(tx, meta.ProductID, order.UserID, order.ID, item.ID, item.Quantity-1, now, exclude)
			if err != nil {
				return deliveryAllocationError(err)
			}
			newAccounts = append([]string{account.ID}, additionalAccounts...)
		} else {
			newAccounts = []string{account.ID}
		}

		newSlots := make([]domain.InventorySlot, 0, item.Quantity)
		newSlotIDs := make(domain.StringArray, 0, item.Quantity)
		for i := 0; i < item.Quantity; i++ {
			slotID := uuid.NewString()
			newSlotIDs = append(newSlotIDs, slotID)
			reservedBy := order.UserID
			orderItemID := item.ID
			activatedAt := now
			accID := newAccounts[i]
			newSlots = append(newSlots, domain.InventorySlot{
				ID: slotID, InventoryAccountID: accID, ProductPriceID: item.ProductPriceID,
				Status: "reserved", ReservedBy: &reservedBy, OrderItemID: &orderItemID,
				ActivatedAt: &activatedAt, AccessExpiresAt: &expiresAt,
				CreatedAt: now, UpdatedAt: now,
			})
		}
		if err := tx.Create(&newSlots).Error; err != nil {
			return fmt.Errorf("create replacement slots: %w", err)
		}

		var replacedBy *string
		if actorUserID != "" {
			replacedBy = &actorUserID
		}
		row := domain.DeliveryReplacement{
			ID: uuid.NewString(), OrderID: order.ID, OrderItemID: item.ID, DeliveryID: delivery.ID,
			ReplacementOf: oldSlotIDs[0], OldInventoryAccountID: stringPtr(slots[0].InventoryAccountID),
			InventoryAccountID: account.ID, OldSlotIDs: oldSlotIDs, NewSlotIDs: newSlotIDs,
			Reason: reason, ComplaintApproved: complaintApproved, Status: "pending",
			ReplacedBy: replacedBy, CreatedAt: now, UpdatedAt: now,
		}
		if err := tx.Create(&row).Error; err != nil {
			return fmt.Errorf("create delivery replacement: %w", err)
		}
		replacement = &row
		return nil
	})
	if err != nil {
		return nil, err
	}
	return replacement, nil
}

func stringPtr(value string) *string { return &value }

func (s *Store) MarkDeliveryReplacementSent(ctx context.Context, replacementID string, now time.Time) error {
	result := s.db.WithContext(ctx).Model(&domain.DeliveryReplacement{}).
		Where("id = ? AND status IN ?", replacementID, []string{"pending", "sending", "failed"}).
		Updates(map[string]any{
			"status": "sent", "email_sent_at": now, "updated_at": now, "error_code": nil,
		})
	if result.Error != nil {
		return fmt.Errorf("mark replacement sent: %w", result.Error)
	}
	return nil
}

func (s *Store) MarkDeliveryReplacementFailed(ctx context.Context, replacementID, errorCode string, now time.Time) error {
	result := s.db.WithContext(ctx).Model(&domain.DeliveryReplacement{}).
		Where("id = ? AND status IN ?", replacementID, []string{"pending", "sending"}).
		Updates(map[string]any{
			"status": "failed", "error_code": errorCode, "updated_at": now,
			"attempts": gorm.Expr("attempts + 1"),
		})
	if result.Error != nil {
		return fmt.Errorf("mark replacement failed: %w", result.Error)
	}
	return nil
}

// ActivateDeliveryAccess fills the per-buyer access window. A retry must not
// move the window: COALESCE keeps the first activation and expiry.
func (s *Store) ActivateDeliveryAccess(ctx context.Context, orderID, orderItemID string, now, expiresAt time.Time) error {
	result := s.db.WithContext(ctx).Model(&domain.InventorySlot{}).
		Where("order_item_id = ? AND status <> ?", orderItemID, "released").
		Where("EXISTS (SELECT 1 FROM order_items oi WHERE oi.id = inventory_slots.order_item_id AND oi.order_id = ?)", orderID).
		Updates(map[string]any{
			"activated_at":      gorm.Expr("COALESCE(activated_at, ?)", now),
			"access_expires_at": gorm.Expr("COALESCE(access_expires_at, ?)", expiresAt),
			"updated_at":        now,
		})
	if result.Error != nil {
		return fmt.Errorf("activate delivery access: %w", result.Error)
	}
	if result.RowsAffected == 0 {
		return service.ErrDeliveryNotFound
	}
	return nil
}

// LoadDeliveryOptions returns credential-free candidates per order item. The
// order and its delivery rows must already exist.
func (s *Store) LoadDeliveryOptions(ctx context.Context, orderID string) ([]service.DeliveryItemOptions, error) {
	var order domain.Order
	if err := s.db.WithContext(ctx).Where("id = ?", orderID).First(&order).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, service.ErrNotFound
		}
		return nil, fmt.Errorf("load order: %w", err)
	}

	type itemRow struct {
		DeliveryID     string
		OrderItemID    string
		ProductPriceID string
		ProductName    string
		DurationName   string
		Quantity       int
	}
	var items []itemRow
	if err := s.db.WithContext(ctx).Table("order_items AS oi").
		Select("d.id AS delivery_id, oi.id AS order_item_id, oi.product_price_id, oi.product_name, oi.duration_name, oi.quantity").
		Joins("JOIN order_deliveries d ON d.order_item_id = oi.id").
		Where("oi.order_id = ?", order.ID).
		Order("oi.id ASC").
		Scan(&items).Error; err != nil {
		return nil, fmt.Errorf("load order item delivery options: %w", err)
	}

	now := s.nowUTC()
	result := make([]service.DeliveryItemOptions, 0, len(items))
	for _, item := range items {
		meta, err := s.deliveryItemMetaTx(s.db.WithContext(ctx), item.ProductPriceID)
		if err != nil {
			return nil, err
		}
		var slots []domain.InventorySlot
		if err := s.db.WithContext(ctx).
			Where("order_item_id = ? AND status <> ?", item.OrderItemID, "released").
			Find(&slots).Error; err != nil {
			return nil, fmt.Errorf("load item slots: %w", err)
		}
		assignedPerAccount := make(map[string]int, len(slots))
		assignedIDs := make([]string, 0, len(slots))
		seenAssigned := make(map[string]bool, len(slots))
		for _, slot := range slots {
			assignedPerAccount[slot.InventoryAccountID]++
			if !seenAssigned[slot.InventoryAccountID] {
				seenAssigned[slot.InventoryAccountID] = true
				assignedIDs = append(assignedIDs, slot.InventoryAccountID)
			}
		}

		var accounts []domain.InventoryAccount
		if err := s.db.WithContext(ctx).
			Where("product_id = ? AND status = ? AND (expires_at IS NULL OR expires_at > ?)", meta.ProductID, "active", now).
			Order("created_at ASC, id ASC").
			Find(&accounts).Error; err != nil {
			return nil, fmt.Errorf("load eligible accounts: %w", err)
		}
		options := make([]service.DeliveryAccountOption, 0, len(accounts))
		for _, account := range accounts {
			usage, err := accountUsageExcludingItemTx(s.db.WithContext(ctx), account.ID, item.OrderItemID)
			if err != nil {
				return nil, err
			}
			usedByCustomer, err := accountUsedByCustomerTx(s.db.WithContext(ctx), account.ID, order.UserID, meta.ProductID, order.ID)
			if err != nil {
				return nil, err
			}
			limit := effectiveSharingLimit(account)
			var available int64
			if err := s.db.WithContext(ctx).Model(&domain.InventorySlot{}).
				Where("inventory_account_id = ? AND status = ?", account.ID, "available").
				Count(&available).Error; err != nil {
				return nil, fmt.Errorf("count available slots: %w", err)
			}
			// usage.Rows counts every non-released row, including empty
			// "available" seats. Only rows minus available are actually occupied.
			// NEC-260: comparing all rows against the sharing limit disabled
			// accounts that still had plenty of empty seats.
			usedSeats := usage.Rows - available
			if usedSeats < 0 {
				usedSeats = 0
			}
			assignedToItem := int64(assignedPerAccount[account.ID])
			usedSlots := usedSeats + assignedToItem
			// RemainingSlots = total capacity headroom under the sharing limit.
			// effectiveLimit - occupied seats, including this item's existing slots
			// (floored at 0, NOT capped at available).
			remaining := int64(limit) - usedSlots
			if remaining < 0 {
				remaining = 0
			}
			buyerAssigned, err := accountUserAssignedTx(s.db.WithContext(ctx), account.ID, order.UserID, item.OrderItemID)
			if err != nil {
				return nil, err
			}
			usedUsers := int(usage.Users)
			if assignedToItem > 0 && !buyerAssigned {
				usedUsers++
			}
			addedUsers := int64(0)
			if !buyerAssigned {
				addedUsers = 1
			}
			// NEC-260: an assignment only adds a new seat when the item does not
			// already occupy this account. Re-selecting that account is
			// idempotent and must remain possible. For qty > 1 the chosen account
			// receives exactly one seat; the rest go to distinct accounts.
			newSeats := int64(1)
			if assignedToItem > 0 {
				newSeats = 0
			}
			canAssign := !usedByCustomer && usedSeats+newSeats <= int64(limit) &&
				usage.Users+addedUsers <= int64(service.MaxSharingLimit)
			options = append(options, service.DeliveryAccountOption{
				InventoryAccountID: account.ID,
				Label:              account.Label,
				Status:             account.Status,
				ExpiresAt:          account.ExpiresAt,
				DaysRemaining:      domain.DaysRemaining(account.ExpiresAt, now),
				SharingLimit:       limit,
				UsedUsers:          usedUsers,
				AssignedUsers:      usedUsers,
				UsedSlots:          int(usedSlots),
				RemainingSlots:     int(remaining),
				UsedByCustomer:     usedByCustomer,
				AssignedToItem:     assignedPerAccount[account.ID] > 0,
				CanAssign:          canAssign,
			})
		}
		sort.SliceStable(options, func(i, j int) bool {
			if options[i].CanAssign != options[j].CanAssign {
				return options[i].CanAssign
			}
			if options[i].UsedByCustomer != options[j].UsedByCustomer {
				return !options[i].UsedByCustomer
			}
			return options[i].RemainingSlots > options[j].RemainingSlots
		})
		result = append(result, service.DeliveryItemOptions{
			DeliveryID: item.DeliveryID, OrderItemID: item.OrderItemID,
			ProductID: meta.ProductID, ProductPriceID: item.ProductPriceID,
			ProductName: item.ProductName, DurationName: item.DurationName,
			Quantity: item.Quantity, AssignedAccountIDs: assignedIDs, Accounts: options,
		})
	}
	return result, nil
}

// attachDeliveryDetails fills the credential-free presentation fields. It is
// called by both the single-delivery and list reads so the admin detail always
// shows the chosen accounts and replacement history.
func (s *Store) attachDeliveryDetails(ctx context.Context, orderID string, rows []domain.OrderDelivery) error {
	if len(rows) == 0 {
		return nil
	}
	type accountRow struct {
		OrderItemID        string
		InventoryAccountID string
		Label              string
		Status             string
		ActivatedAt        *time.Time
		AccessExpiresAt    *time.Time
	}
	var accounts []accountRow
	if err := s.db.WithContext(ctx).Table("inventory_slots AS s").
		Select("s.order_item_id, s.inventory_account_id, COALESCE(a.label, '') AS label, a.status, s.activated_at, s.access_expires_at").
		Joins("JOIN inventory_accounts a ON a.id = s.inventory_account_id").
		Where("s.order_item_id IN (SELECT id FROM order_items WHERE order_id = ?) AND s.status <> ?", orderID, "released").
		Order("s.created_at ASC, s.id ASC").
		Scan(&accounts).Error; err != nil {
		return fmt.Errorf("load delivery assigned accounts: %w", err)
	}
	now := s.nowUTC()
	byItem := make(map[string][]domain.DeliveryAssignedAccount)
	for _, row := range accounts {
		byItem[row.OrderItemID] = append(byItem[row.OrderItemID], domain.DeliveryAssignedAccount{
			InventoryAccountID: row.InventoryAccountID, Label: row.Label, Status: row.Status,
			ActivatedAt: row.ActivatedAt, AccessExpiresAt: row.AccessExpiresAt,
			DaysRemaining: domain.DaysRemaining(row.AccessExpiresAt, now),
		})
	}

	var replacements []domain.DeliveryReplacement
	if err := s.db.WithContext(ctx).
		Where("order_id = ?", orderID).
		Order("created_at DESC, id DESC").
		Find(&replacements).Error; err != nil {
		return fmt.Errorf("load delivery replacements: %w", err)
	}
	byDelivery := make(map[string][]domain.DeliveryReplacement)
	for _, replacement := range replacements {
		byDelivery[replacement.DeliveryID] = append(byDelivery[replacement.DeliveryID], replacement)
	}
	for i := range rows {
		rows[i].AssignedAccounts = byItem[rows[i].OrderItemID]
		rows[i].Replacements = byDelivery[rows[i].ID]
	}
	return nil
}

// normalizeReason is shared by the service validation and repository guard.
func normalizeReason(reason string) string {
	return strings.TrimSpace(reason)
}
