package gormrepo

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/necly/services/internal/domain"
	"github.com/necly/services/internal/service"
	"gorm.io/gorm"
)

// addNEC260AvailableSlots seeds empty seat rows. Production accounts keep both
// occupied and available rows under the same sharing limit.
func addNEC260AvailableSlots(t *testing.T, db *gorm.DB, accountID, priceID string, count int) {
	t.Helper()
	now := time.Now().UTC()
	for i := 0; i < count; i++ {
		if err := db.Create(&domain.InventorySlot{
			ID: uuid.NewString(), InventoryAccountID: accountID, ProductPriceID: priceID,
			Status: "available", CreatedAt: now, UpdatedAt: now,
		}).Error; err != nil {
			t.Fatalf("seed available slot: %v", err)
		}
	}
}

func nec260OptionsByAccount(t *testing.T, options []service.DeliveryItemOptions) map[string]service.DeliveryAccountOption {
	t.Helper()
	if len(options) != 1 {
		t.Fatalf("delivery options = %d items, want 1", len(options))
	}
	byAccount := make(map[string]service.DeliveryAccountOption, len(options[0].Accounts))
	for _, option := range options[0].Accounts {
		byAccount[option.InventoryAccountID] = option
	}
	return byAccount
}

// TestNEC260DeliveryOptionsCountsOccupiedSeats reproduces the production shape:
// two accounts with five total rows, four still available and one reserved by
// the current item. Both must stay assignable and report used_slots=1.
func TestNEC260DeliveryOptionsCountsOccupiedSeats(t *testing.T) {
	fixture := newNEC97Fixture(t)
	ctx := context.Background()
	buyer := fixture.user(t, "nec260-buyer")
	first := fixture.account(t, "nec260-utama", 5, nil)
	second := fixture.account(t, "nec260-cadangan", 5, nil)

	order := fixture.order(t, buyer, first, 2, domain.OrderPaid)
	var slots []domain.InventorySlot
	if err := fixture.db.Where("order_item_id = ? AND status <> ?", order.Items[0].ID, "released").
		Order("id ASC").Find(&slots).Error; err != nil {
		t.Fatal(err)
	}
	if len(slots) != 2 {
		t.Fatalf("item slots = %d, want 2", len(slots))
	}
	// The fixture puts both slots on the first account; split them to match a
	// NEC-256 qty=2 allocation across two distinct accounts.
	if err := fixture.db.Model(&domain.InventorySlot{}).Where("id = ?", slots[1].ID).
		Update("inventory_account_id", second).Error; err != nil {
		t.Fatal(err)
	}
	addNEC260AvailableSlots(t, fixture.db, first, fixture.priceID, 4)
	addNEC260AvailableSlots(t, fixture.db, second, fixture.priceID, 4)

	options, err := fixture.store.LoadDeliveryOptions(ctx, order.ID)
	if err != nil {
		t.Fatalf("load delivery options: %v", err)
	}
	byAccount := nec260OptionsByAccount(t, options)
	for _, accountID := range []string{first, second} {
		option, ok := byAccount[accountID]
		if !ok {
			t.Fatalf("account %s missing from delivery options", accountID)
		}
		if !option.AssignedToItem {
			t.Fatalf("account %s assigned_to_item = false, want true", accountID)
		}
		if !option.CanAssign {
			t.Fatalf("account %s can_assign = false, want true: %+v", accountID, option)
		}
		if option.UsedSlots != 1 || option.SharingLimit != 5 || option.RemainingSlots != 4 {
			t.Fatalf("account %s counters used=%d limit=%d remaining=%d, want 1/5/4",
				accountID, option.UsedSlots, option.SharingLimit, option.RemainingSlots)
		}
	}
}

// TestNEC260DeliveryOptionsRejectsFullAccount keeps the genuinely full account
// disabled after the used-seat fix.
func TestNEC260DeliveryOptionsRejectsFullAccount(t *testing.T) {
	fixture := newNEC97Fixture(t)
	ctx := context.Background()
	full := fixture.account(t, "nec260-full", 5, nil)
	for i := 0; i < 5; i++ {
		fixture.order(t, fixture.user(t, "nec260-full-user"), full, 1, domain.OrderProcessing)
	}

	order := fixture.order(t, fixture.user(t, "nec260-new-buyer"), "", 1, domain.OrderPaid)
	options, err := fixture.store.LoadDeliveryOptions(ctx, order.ID)
	if err != nil {
		t.Fatal(err)
	}
	option, ok := nec260OptionsByAccount(t, options)[full]
	if !ok {
		t.Fatal("full account missing from delivery options")
	}
	if option.CanAssign {
		t.Fatalf("full account can_assign = true, want false: %+v", option)
	}
	if option.UsedSlots != 5 || option.RemainingSlots != 0 {
		t.Fatalf("full account counters used=%d remaining=%d, want 5/0", option.UsedSlots, option.RemainingSlots)
	}
}

// TestNEC260DeliveryOptionsKeepsUsedByCustomerDisabled guards the anti-reuse
// rule independently from seat capacity.
func TestNEC260DeliveryOptionsKeepsUsedByCustomerDisabled(t *testing.T) {
	fixture := newNEC97Fixture(t)
	ctx := context.Background()
	buyer := fixture.user(t, "nec260-repeat-buyer")
	reused := fixture.account(t, "nec260-reused", 5, nil)
	fixture.order(t, buyer, reused, 1, domain.OrderProcessing)

	order := fixture.order(t, buyer, "", 1, domain.OrderPaid)
	options, err := fixture.store.LoadDeliveryOptions(ctx, order.ID)
	if err != nil {
		t.Fatal(err)
	}
	option, ok := nec260OptionsByAccount(t, options)[reused]
	if !ok {
		t.Fatal("reused account missing from delivery options")
	}
	if !option.UsedByCustomer {
		t.Fatalf("account used_by_customer = false, want true: %+v", option)
	}
	if option.CanAssign {
		t.Fatalf("reused account can_assign = true, want false: %+v", option)
	}
}

// TestNEC260CheckoutQtyTwoOptionsAssignableWithoutDuplicateSlots runs the real
// checkout path first: qty=2 reserves one slot on each of two five-seat
// accounts, leaving four empty seats apiece. The delivery options must be
// assignable, and assigning the first account twice must move the existing
// slots without creating duplicates.
func TestNEC260CheckoutQtyTwoOptionsAssignableWithoutDuplicateSlots(t *testing.T) {
	fixture := newCheckoutFixture(t)
	ctx := context.Background()
	now := time.Now().UTC()

	// Keep the checkout fixture's base account out of the candidate list so the
	// order lands on the two accounts that mirror production.
	if err := fixture.db.Model(&domain.InventoryAccount{}).Where("id = ?", fixture.accountA).
		Update("status", "inactive").Error; err != nil {
		t.Fatal(err)
	}
	createAccount := func(label string) string {
		id := uuid.NewString()
		if err := fixture.db.Create(&domain.InventoryAccount{
			ID: id, ProductID: fixture.product, Label: label,
			EncryptedCredentials: []byte("nec260-" + label), Status: "active",
			SharingLimit: 5, CreatedAt: now, UpdatedAt: now,
		}).Error; err != nil {
			t.Fatalf("seed account %s: %v", label, err)
		}
		addNEC260AvailableSlots(t, fixture.db, id, fixture.price, 5)
		return id
	}
	first := createAccount("nec260-checkout-1")
	second := createAccount("nec260-checkout-2")

	input := fixture.input(fixture.userA, "nec260-checkout-qty2", "")
	input.Items = []service.CheckoutItemInput{{ProductPriceID: fixture.price, Quantity: 2}}
	result, err := fixture.service(&stubProvider{}).Checkout(ctx, input)
	if err != nil {
		t.Fatalf("checkout qty=2: %v", err)
	}
	order := result.Order
	item := order.Items[0]

	var itemSlots []domain.InventorySlot
	if err := fixture.db.Where("order_item_id = ? AND status <> ?", item.ID, "released").Find(&itemSlots).Error; err != nil {
		t.Fatal(err)
	}
	if len(itemSlots) != 2 {
		t.Fatalf("reserved slots = %d, want 2", len(itemSlots))
	}
	assigned := map[string]bool{itemSlots[0].InventoryAccountID: true, itemSlots[1].InventoryAccountID: true}
	if len(assigned) != 2 || !assigned[first] || !assigned[second] {
		t.Fatalf("reserved accounts = %v, want %s and %s", assigned, first, second)
	}

	if err := fixture.db.Model(&domain.Order{}).Where("id = ?", order.ID).
		Update("status", domain.OrderPaid).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.EnsureOrderDeliveries(ctx, order.ID, now); err != nil {
		t.Fatalf("ensure deliveries: %v", err)
	}

	options, err := fixture.store.LoadDeliveryOptions(ctx, order.ID)
	if err != nil {
		t.Fatalf("load delivery options: %v", err)
	}
	byAccount := nec260OptionsByAccount(t, options)
	for _, accountID := range []string{first, second} {
		option := byAccount[accountID]
		if !option.CanAssign || option.UsedSlots != 1 || option.RemainingSlots != 4 {
			t.Fatalf("account %s option = %+v, want can_assign=true used_slots=1 remaining_slots=4", accountID, option)
		}
	}

	deliveries, err := fixture.store.ListOrderDeliveries(ctx, order.ID)
	if err != nil || len(deliveries) != 1 {
		t.Fatalf("deliveries = %d, %v", len(deliveries), err)
	}
	delivery := deliveries[0]
	if err := fixture.db.Model(&domain.Order{}).Where("id = ?", order.ID).
		Update("status", domain.OrderProcessing).Error; err != nil {
		t.Fatal(err)
	}
	totalSlotsBefore := countRows(t, fixture.db, &domain.InventorySlot{})
	for i := 0; i < 2; i++ {
		if _, err := fixture.store.AssignDeliveryAccount(ctx, order.ID, delivery.ID, first, now); err != nil {
			t.Fatalf("assign attempt %d: %v", i+1, err)
		}
	}
	totalSlotsAfter := countRows(t, fixture.db, &domain.InventorySlot{})
	if totalSlotsAfter != totalSlotsBefore {
		t.Fatalf("inventory slots changed during assignment: before=%d after=%d", totalSlotsBefore, totalSlotsAfter)
	}
	var afterSlots []domain.InventorySlot
	if err := fixture.db.Where("order_item_id = ? AND status <> ?", item.ID, "released").Find(&afterSlots).Error; err != nil {
		t.Fatal(err)
	}
	if len(afterSlots) != 2 {
		t.Fatalf("item slots after assignment = %d, want 2", len(afterSlots))
	}
	afterAccounts := map[string]bool{afterSlots[0].InventoryAccountID: true, afterSlots[1].InventoryAccountID: true}
	if len(afterAccounts) != 2 || !afterAccounts[first] || !afterAccounts[second] {
		t.Fatalf("slot accounts after assignment = %v, want %s and %s", afterAccounts, first, second)
	}
}
