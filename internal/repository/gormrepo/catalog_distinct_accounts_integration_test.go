package gormrepo

import (
	"context"
	"testing"

	"github.com/necly/services/internal/domain"
	"github.com/necly/services/internal/service"
)

// NEC-256/NEC-257: the storefront stepper reads max_distinct_accounts instead
// of falling back to available_slots. The catalog must therefore count
// inventory accounts, not slots, and must honour the optional customer id.
func TestNEC256CatalogExposesMaxDistinctAccounts(t *testing.T) {
	fixture := newCheckoutFixture(t)
	active := true

	// Base fixture has two free slots but both belong to one inventory account.
	detail := catalogDetailForNEC256(t, fixture.store, context.Background(), fixture.product)
	assertNEC256PriceCounts(t, detail, fixture.price, 2, 1)

	products, _, err := fixture.store.ListProductsWithStock(context.Background(), service.ProductFilter{Active: &active}, 1, 100)
	if err != nil {
		t.Fatalf("list products with stock: %v", err)
	}
	listDetail := &domain.ProductWithStock{}
	found := false
	for i := range products {
		if products[i].ID == fixture.product {
			listDetail = &products[i]
			found = true
			break
		}
	}
	if !found {
		t.Fatal("fixture product is missing from the catalog list")
	}
	assertNEC256PriceCounts(t, listDetail, fixture.price, 2, 1)

	// A second account contributes a second distinct account, not just a slot.
	fixture.addDistinctSlot(t)
	detail = catalogDetailForNEC256(t, fixture.store, context.Background(), fixture.product)
	assertNEC256PriceCounts(t, detail, fixture.price, 3, 2)

	svc := fixture.service(&stubProvider{})
	first, err := svc.Checkout(context.Background(), fixture.input(fixture.userA, "nec256-catalog-first", ""))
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
	// Account selection is deterministic by UUID order, not by seed order.
	// If customer A used the two-slot account, both accounts still have a free
	// slot; if A used the one-slot account, only the two-slot account remains.
	anonAccounts := 1
	if firstSlots[0].InventoryAccountID == fixture.accountA {
		anonAccounts = 2
	}

	// Anonymous callers get the unfiltered count; signed-in callers get the
	// checkout-relevant count with their own account excluded.
	detail = catalogDetailForNEC256(t, fixture.store, context.Background(), fixture.product)
	assertNEC256PriceCounts(t, detail, fixture.price, 2, anonAccounts)
	// Customer A has used exactly one account. Whichever account was picked,
	// the other one still has a free slot and has not been used by A, so A must
	// still see exactly one allocatable account. (The previously hardcoded
	// anonAccounts-1 was only correct when the first slot came from accountA.)
	detailA := catalogDetailForNEC256(t, fixture.store, service.WithCatalogUserID(context.Background(), fixture.userA), fixture.product)
	assertNEC256PriceCounts(t, detailA, fixture.price, 2, 1)
	detailB := catalogDetailForNEC256(t, fixture.store, service.WithCatalogUserID(context.Background(), fixture.userB), fixture.product)
	assertNEC256PriceCounts(t, detailB, fixture.price, 2, anonAccounts)

	// After customer A takes the second account too, only the leftover slot on
	// the first account remains: anonymous sees 1, customer A sees 0.
	if _, err := svc.Checkout(context.Background(), fixture.input(fixture.userA, "nec256-catalog-second", "")); err != nil {
		t.Fatalf("second checkout: %v", err)
	}
	detail = catalogDetailForNEC256(t, fixture.store, context.Background(), fixture.product)
	assertNEC256PriceCounts(t, detail, fixture.price, 1, 1)
	detailA = catalogDetailForNEC256(t, fixture.store, service.WithCatalogUserID(context.Background(), fixture.userA), fixture.product)
	assertNEC256PriceCounts(t, detailA, fixture.price, 1, 0)
}

func catalogDetailForNEC256(t *testing.T, store *Store, ctx context.Context, productID string) *domain.ProductWithStock {
	t.Helper()
	detail, err := store.GetProductWithStock(ctx, productID)
	if err != nil {
		t.Fatalf("get product with stock: %v", err)
	}
	return detail
}

func assertNEC256PriceCounts(t *testing.T, detail *domain.ProductWithStock, priceID string, wantSlots, wantAccounts int) {
	t.Helper()
	for _, price := range detail.Prices {
		if price.ID != priceID {
			continue
		}
		if price.AvailableSlots != wantSlots {
			t.Errorf("available_slots = %d, want %d", price.AvailableSlots, wantSlots)
		}
		if price.MaxDistinctAccounts != wantAccounts {
			t.Errorf("max_distinct_accounts = %d, want %d", price.MaxDistinctAccounts, wantAccounts)
		}
		return
	}
	t.Fatalf("price %s is missing from catalog response", priceID)
}
