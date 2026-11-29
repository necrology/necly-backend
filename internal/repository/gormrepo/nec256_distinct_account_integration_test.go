package gormrepo

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/necly/services/internal/domain"
	"github.com/necly/services/internal/service"
)

// NEC-256: one customer = one physical inventory account per unit. These tests
// run against real PostgreSQL through the standard testdb fixture.
func TestNEC256QuantityTwoUsesTwoDistinctInventoryAccounts(t *testing.T) {
	fixture := newCheckoutFixture(t)
	fixture.addDistinctSlot(t)
	provider := &stubProvider{}
	svc := fixture.service(provider)

	input := fixture.input(fixture.userA, "nec256-qty2-distinct", "")
	input.Items = []service.CheckoutItemInput{{ProductPriceID: fixture.price, Quantity: 2}}
	result, err := svc.Checkout(context.Background(), input)
	if err != nil {
		t.Fatalf("checkout qty=2: %v", err)
	}

	var slots []domain.InventorySlot
	if err := fixture.db.Where("order_item_id = ?", result.Order.Items[0].ID).Find(&slots).Error; err != nil {
		t.Fatal(err)
	}
	if len(slots) != 2 {
		t.Fatalf("reserved slots = %d, want 2", len(slots))
	}
	if slots[0].InventoryAccountID == slots[1].InventoryAccountID {
		t.Fatalf("both slots came from account %s; NEC-256 requires distinct accounts", slots[0].InventoryAccountID)
	}
	if slots[0].OrderItemID == nil || *slots[0].OrderItemID != result.Order.Items[0].ID ||
		slots[1].OrderItemID == nil || *slots[1].OrderItemID != result.Order.Items[0].ID {
		t.Fatal("reserved slots are not attached to the order item")
	}
}

func TestNEC256QuantityTwoFailsWhenOnlyOneAccountHasFreeSlots(t *testing.T) {
	fixture := newCheckoutFixture(t)
	// Base fixture: two available slots, both on the same inventory account.
	provider := &stubProvider{}
	svc := fixture.service(provider)

	input := fixture.input(fixture.userA, "nec256-qty2-one-account", "")
	input.Items = []service.CheckoutItemInput{{ProductPriceID: fixture.price, Quantity: 2}}
	_, err := svc.Checkout(context.Background(), input)
	var distinctErr *service.InsufficientDistinctAccountsError
	if !errors.As(err, &distinctErr) {
		t.Fatalf("error = %v, want InsufficientDistinctAccountsError", err)
	}
	if distinctErr.Available != 1 || distinctErr.Requested != 2 {
		t.Fatalf("counts = %d/%d, want 1/2", distinctErr.Available, distinctErr.Requested)
	}
	if provider.calls.Load() != 0 {
		t.Fatalf("provider calls = %d, want 0 after rejected checkout", provider.calls.Load())
	}
	assertCheckoutMutationCounts(t, fixture.db, 0, 0, 3)
}

func TestNEC256RepeatCustomerGetsUnusedAccountThenFails(t *testing.T) {
	fixture := newCheckoutFixture(t)
	provider := &stubProvider{}
	svc := fixture.service(provider)

	first, err := svc.Checkout(context.Background(), fixture.input(fixture.userA, "nec256-first", ""))
	if err != nil {
		t.Fatalf("first checkout: %v", err)
	}
	var firstSlots []domain.InventorySlot
	if err := fixture.db.Where("order_item_id = ?", first.Order.Items[0].ID).Find(&firstSlots).Error; err != nil {
		t.Fatal(err)
	}
	if len(firstSlots) != 1 {
		t.Fatalf("first checkout slots = %d, want 1", len(firstSlots))
	}
	firstAccount := firstSlots[0].InventoryAccountID

	// An unused account becomes available. The customer already holds one slot
	// on the first account, so the second purchase must use the new account.
	fixture.addDistinctSlot(t)
	second, err := svc.Checkout(context.Background(), fixture.input(fixture.userA, "nec256-second", ""))
	if err != nil {
		t.Fatalf("repeat checkout with an unused account: %v", err)
	}
	var secondSlots []domain.InventorySlot
	if err := fixture.db.Where("order_item_id = ?", second.Order.Items[0].ID).Find(&secondSlots).Error; err != nil {
		t.Fatal(err)
	}
	if len(secondSlots) != 1 {
		t.Fatalf("second checkout slots = %d, want 1", len(secondSlots))
	}
	if secondSlots[0].InventoryAccountID == firstAccount {
		t.Fatalf("customer reused account %s", firstAccount)
	}
	if secondSlots[0].InventoryAccountID != fixture.accountB {
		t.Fatalf("second account = %s, want newly added %s", secondSlots[0].InventoryAccountID, fixture.accountB)
	}

	// The customer now holds every account for this product. A third checkout
	// must fail with a clear, distinct-accounts error, not "already subscribed".
	_, err = svc.Checkout(context.Background(), fixture.input(fixture.userA, "nec256-third", ""))
	var distinctErr *service.InsufficientDistinctAccountsError
	if !errors.As(err, &distinctErr) {
		t.Fatalf("third checkout error = %v, want InsufficientDistinctAccountsError", err)
	}
	if distinctErr.Available != 0 || distinctErr.Requested != 1 {
		t.Fatalf("counts = %d/%d, want 0/1", distinctErr.Available, distinctErr.Requested)
	}
	if provider.calls.Load() != 2 {
		t.Fatalf("provider calls = %d, want 2", provider.calls.Load())
	}
}

func TestNEC256RepeatCustomerDoesNotReceiveAccountFromCancelledOrder(t *testing.T) {
	fixture := newCheckoutFixture(t)
	svc := fixture.service(&stubProvider{})

	first, err := svc.Checkout(context.Background(), fixture.input(fixture.userA, "nec256-cancel-first", ""))
	if err != nil {
		t.Fatalf("first checkout: %v", err)
	}
	// Cancelling at the order level (baris 136) releases the slot. The account
	// should become available again rather than blocking this customer forever.
	if err := fixture.db.Model(&domain.Order{}).Where("id = ?", first.Order.ID).
		Update("status", domain.OrderCancelled).Error; err != nil {
		t.Fatal(err)
	}
	if err := fixture.store.CancelAndRelease(context.Background(), first.Order.ID, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}

	second, err := svc.Checkout(context.Background(), fixture.input(fixture.userA, "nec256-cancel-second", ""))
	if err != nil {
		t.Fatalf("checkout after cancellation: %v", err)
	}
	if second.Order.ID == first.Order.ID {
		t.Fatal("cancellation replayed the original order")
	}
}

func TestNEC256DifferentCustomersMayUseTheSameAccount(t *testing.T) {
	fixture := newCheckoutFixture(t)
	svc := fixture.service(&stubProvider{})

	resultA, err := svc.Checkout(context.Background(), fixture.input(fixture.userA, "nec256-customer-a", ""))
	if err != nil {
		t.Fatalf("customer A checkout: %v", err)
	}
	resultB, err := svc.Checkout(context.Background(), fixture.input(fixture.userB, "nec256-customer-b", ""))
	if err != nil {
		t.Fatalf("customer B checkout: %v", err)
	}
	if resultA.Order.ID == resultB.Order.ID {
		t.Fatal("two customers received the same order")
	}
	var slotsA, slotsB []domain.InventorySlot
	fixture.db.Where("order_item_id = ?", resultA.Order.Items[0].ID).Find(&slotsA)
	fixture.db.Where("order_item_id = ?", resultB.Order.Items[0].ID).Find(&slotsB)
	if len(slotsA) != 1 || len(slotsB) != 1 {
		t.Fatalf("slots A/B = %d/%d, want 1/1", len(slotsA), len(slotsB))
	}
	if slotsA[0].InventoryAccountID != slotsB[0].InventoryAccountID {
		t.Fatalf("NEC-256 restricts reuse per customer, not across customers: %s vs %s",
			slotsA[0].InventoryAccountID, slotsB[0].InventoryAccountID)
	}
}

func TestNEC256FindDistinctAvailableAccountsCountsUnusedAccountsOnly(t *testing.T) {
	fixture := newCheckoutFixture(t)
	svc := fixture.service(&stubProvider{})

	if _, err := svc.Checkout(context.Background(), fixture.input(fixture.userA, "nec256-count-first", "")); err != nil {
		t.Fatalf("first checkout: %v", err)
	}
	count, err := fixture.store.FindDistinctAvailableAccounts(context.Background(), fixture.price, fixture.userA, 1)
	if err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("distinct accounts for existing customer = %d, want 0", count)
	}
	count, err = fixture.store.FindDistinctAvailableAccounts(context.Background(), fixture.price, fixture.userB, 1)
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("distinct accounts for new customer = %d, want 1", count)
	}

	fixture.addDistinctSlot(t)
	count, err = fixture.store.FindDistinctAvailableAccounts(context.Background(), fixture.price, fixture.userA, 1)
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("distinct accounts after adding an unused account = %d, want 1", count)
	}
}

func TestNEC256ConcurrentQtyTwoDoesNotOversellDistinctAccounts(t *testing.T) {
	fixture := newCheckoutFixture(t)
	// Three accounts, one slot each: exactly enough for two concurrent qty=2
	// checkouts to oversell if locks were not held.
	for i := 0; i < 2; i++ {
		fixture.addDistinctSlot(t)
	}
	svc := fixture.service(&stubProvider{})

	const workers = 2
	errs := make([]error, workers)
	done := make(chan struct{}, workers)
	for i := 0; i < workers; i++ {
		go func(n int) {
			key := "nec256-concurrent-" + uuid.NewString()
			input := fixture.input(fixture.userB, key, "")
			input.Items = []service.CheckoutItemInput{{ProductPriceID: fixture.price, Quantity: 2}}
			_, errs[n] = svc.Checkout(context.Background(), input)
			done <- struct{}{}
		}(i)
	}
	for i := 0; i < workers; i++ {
		<-done
	}
	succeeded, insufficient := 0, 0
	for _, err := range errs {
		if err == nil {
			succeeded++
			continue
		}
		var distinctErr *service.InsufficientDistinctAccountsError
		var qtyErr *service.QuantityExceedsStockError
		if errors.As(err, &distinctErr) || errors.As(err, &qtyErr) {
			insufficient++
			continue
		}
		t.Fatalf("unexpected error: %v", err)
	}
	if succeeded != 1 || insufficient != 1 {
		t.Fatalf("success=%d insufficient=%d, want 1/1: %v", succeeded, insufficient, errs)
	}
}
