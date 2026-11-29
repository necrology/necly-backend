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

// NEC-258 reproduces the production shape against real PostgreSQL: two active
// accounts with sharing_limit 5, but only one has inventory_slots. Dashboard
// capacity must not turn the empty account into five sellable seats, and
// checkout must still require two distinct accounts for quantity two.
func TestNEC258AccountsWithoutSlotsAreNotSellableOrCountedAsDistinct(t *testing.T) {
	fixture := newCheckoutFixture(t)
	ctx := context.Background()
	now := time.Now().UTC()

	productID := uuid.NewString()
	product := domain.Product{
		ID: productID, CategoryID: fixture.category, Name: "NEC-258 ChatGPT",
		Slug: "nec258-" + productID[:8], Active: true, CreatedAt: now, UpdatedAt: now,
	}
	if err := fixture.db.Create(&product).Error; err != nil {
		t.Fatalf("seed product: %v", err)
	}
	priceID := uuid.NewString()
	price := domain.ProductPrice{
		ID: priceID, ProductID: productID, DurationID: fixture.duration,
		Amount: 186000, Currency: "IDR", Active: true, CreatedAt: now, UpdatedAt: now,
	}
	if err := fixture.db.Create(&price).Error; err != nil {
		t.Fatalf("seed price: %v", err)
	}

	cipher, err := service.NewCredentialCipher("MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	if err != nil {
		t.Fatalf("cipher: %v", err)
	}
	admin := service.NewAdminInventoryService(fixture.store, cipher)

	withSlots, err := admin.CreateInventoryAccount(ctx, service.CreateInventoryAccountInput{
		ProductID:       productID,
		AccountEmail:    "nec258-ready@example.test",
		AccountPassword: "pass",
		Label:           "siap jual",
		SharingLimit:    5,
		InitialSlots:    5,
	})
	if err != nil {
		t.Fatalf("create account with initial slots: %v", err)
	}
	empty, err := admin.CreateInventoryAccount(ctx, service.CreateInventoryAccountInput{
		ProductID:       productID,
		AccountEmail:    "nec258-empty@example.test",
		AccountPassword: "pass",
		Label:           "belum punya slot",
		SharingLimit:    5,
	})
	if err != nil {
		t.Fatalf("create account without slots: %v", err)
	}

	accounts, total, err := admin.ListInventoryAccounts(ctx, service.InventoryAccountFilter{ProductID: productID}, 1, 20)
	if err != nil {
		t.Fatalf("list accounts: %v", err)
	}
	if total != 2 || len(accounts) != 2 {
		t.Fatalf("accounts = %d/%d, want 2", total, len(accounts))
	}
	byID := map[string]domain.InventoryAccount{}
	for _, account := range accounts {
		byID[account.ID] = account
	}
	ready, ok := byID[withSlots.ID]
	if !ok {
		t.Fatal("ready account missing from list")
	}
	notReady, ok := byID[empty.ID]
	if !ok {
		t.Fatal("empty account missing from list")
	}
	if ready.TotalSlots != 5 || ready.AvailableSlots != 5 || ready.SellableSlots != 5 ||
		!ready.HasSlots || ready.CreatableSlots != 0 || ready.CanCreateSlots {
		t.Fatalf("ready capacity = %+v, want total/available/sellable 5, has_slots=true, no creation room", ready)
	}
	if notReady.TotalSlots != 0 || notReady.AvailableSlots != 0 || notReady.SellableSlots != 0 ||
		notReady.HasSlots || notReady.CreatableSlots != 5 || !notReady.CanCreateSlots {
		t.Fatalf("empty capacity = %+v, want total/available/sellable 0, has_slots=false, five creatable", notReady)
	}
	// The legacy field intentionally keeps its old meaning; the two new fields
	// are what the dashboard must use to describe the account.
	if ready.RemainingSlots != 5 || notReady.RemainingSlots != 5 {
		t.Fatalf("remaining_slots = %d/%d, want 5/5", ready.RemainingSlots, notReady.RemainingSlots)
	}

	detail, err := fixture.store.GetProductWithStock(ctx, productID)
	if err != nil {
		t.Fatalf("catalog detail: %v", err)
	}
	if len(detail.Prices) != 1 || detail.Prices[0].ID != priceID {
		t.Fatalf("catalog prices = %+v, want only %s", detail.Prices, priceID)
	}
	if detail.Prices[0].AvailableSlots != 5 || detail.Prices[0].MaxDistinctAccounts != 1 {
		t.Fatalf("catalog stock = available %d distinct %d, want 5/1", detail.Prices[0].AvailableSlots, detail.Prices[0].MaxDistinctAccounts)
	}

	input := fixture.input(fixture.userA, "nec258-empty-account-"+uuid.NewString(), "")
	input.Items = []service.CheckoutItemInput{{ProductPriceID: priceID, Quantity: 2}}
	_, err = fixture.service(&stubProvider{}).Checkout(ctx, input)
	var distinctErr *service.InsufficientDistinctAccountsError
	if !errors.As(err, &distinctErr) {
		t.Fatalf("checkout error = %v, want InsufficientDistinctAccountsError", err)
	}
	if distinctErr.Available != 1 || distinctErr.Requested != 2 {
		t.Fatalf("distinct accounts = %d/%d, want 1/2", distinctErr.Available, distinctErr.Requested)
	}
}
