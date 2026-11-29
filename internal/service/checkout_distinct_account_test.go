package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/necly/services/internal/domain"
)

type fakeCheckoutProvider struct{ calls atomic.Int32 }

func (p *fakeCheckoutProvider) Name() string { return "test" }
func (p *fakeCheckoutProvider) CreatePayment(_ context.Context, req PaymentRequest) (*PaymentInitiation, error) {
	p.calls.Add(1)
	return &PaymentInitiation{ProviderPaymentID: "pay-" + req.OrderID, Status: "pending", CheckoutURL: "https://pay.test/" + req.OrderID}, nil
}
func (p *fakeCheckoutProvider) VerifyWebhook(map[string]string, []byte) (*PaymentEvent, error) {
	return nil, nil
}

// distinctAccountRepository is a small in-memory CheckoutRepository that
// models the NEC-256 allocation rule: one physical inventory account may be
// allocated to a customer at most once for a product, and qty N requires N
// different accounts. It exercises the service path (error propagation and
// idempotent replay) without a database; SQL behaviour is covered by the
// gormrepo PostgreSQL integration tests.
type distinctAccountRepository struct {
	mu       sync.Mutex
	accounts []string
	used     map[string]map[string]bool
	next     int
	attempts map[string]*domain.CheckoutAttempt
	orders   map[string]*domain.Order
	payments map[string]*domain.Payment
	// reserved records the accounts allocated per order item so tests can
	// assert that qty 2 really produced two different account IDs.
	reserved map[string][]string
}

func newDistinctAccountRepository(accounts ...string) *distinctAccountRepository {
	return &distinctAccountRepository{
		accounts: accounts,
		used:     map[string]map[string]bool{},
		attempts: map[string]*domain.CheckoutAttempt{},
		orders:   map[string]*domain.Order{},
		payments: map[string]*domain.Payment{},
		reserved: map[string][]string{},
	}
}

func (r *distinctAccountRepository) key(userID, key string) string { return userID + "|" + key }

func (r *distinctAccountRepository) BeginCheckout(_ context.Context, cmd CheckoutCommand) (*CheckoutReservation, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	key := r.key(cmd.UserID, cmd.IdempotencyKey)
	if order, ok := r.orders[key]; ok {
		return &CheckoutReservation{State: CheckoutReplay, Order: order, Payment: r.payments[key], Attempt: r.attempts[key]}, nil
	}
	if attempt, ok := r.attempts[key]; ok {
		return &CheckoutReservation{State: CheckoutInProgress, Attempt: attempt}, nil
	}

	if r.used[cmd.UserID] == nil {
		r.used[cmd.UserID] = map[string]bool{}
	}

	// Pre-flight capacity check so a rejection never leaves an attempt row.
	for _, item := range cmd.Items {
		available := 0
		for _, account := range r.accounts {
			if !r.used[cmd.UserID][account] {
				available++
			}
		}
		if available < item.Quantity {
			return nil, &InsufficientDistinctAccountsError{Available: int64(available), Requested: int64(item.Quantity)}
		}
	}

	r.next++
	order := &domain.Order{
		ID: fmt.Sprintf("order-%d", r.next), Number: fmt.Sprintf("ORD-%d", r.next),
		UserID: cmd.UserID, Status: domain.OrderPending, Currency: "IDR",
		Total: int64(cmd.Items[0].Quantity) * 10000, PaymentDueAt: cmd.PaymentDueAt,
		CreatedAt: cmd.Now, UpdatedAt: cmd.Now,
	}
	var itemSlots []string
	for _, item := range cmd.Items {
		order.Items = append(order.Items, domain.OrderItem{
			ID: fmt.Sprintf("item-%d", r.next), OrderID: order.ID,
			ProductPriceID: item.ProductPriceID, Quantity: item.Quantity,
		})
		for _, account := range r.accounts {
			if len(itemSlots) >= item.Quantity {
				break
			}
			if r.used[cmd.UserID][account] {
				continue
			}
			r.used[cmd.UserID][account] = true
			itemSlots = append(itemSlots, account)
		}
	}
	r.reserved[order.ID] = itemSlots
	attempt := &domain.CheckoutAttempt{
		ID: fmt.Sprintf("attempt-%d", r.next), UserID: cmd.UserID,
		IdempotencyKey: cmd.IdempotencyKey, RequestFingerprint: cmd.Fingerprint,
		State: "reserved", OrderID: &order.ID,
	}
	r.orders[key] = order
	r.attempts[key] = attempt
	return &CheckoutReservation{State: CheckoutReserved, Order: order, Attempt: attempt}, nil
}

func (r *distinctAccountRepository) ClaimProviderCall(context.Context, string, time.Time) (bool, error) {
	return true, nil
}
func (r *distinctAccountRepository) SaveProviderResult(context.Context, string, string, string, string, time.Time) error {
	return nil
}
func (r *distinctAccountRepository) CompleteCheckout(_ context.Context, attemptID string, payment *domain.Payment) (*domain.Payment, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for key, attempt := range r.attempts {
		if attempt.ID == attemptID {
			attempt.State = "completed"
			payment.OrderID = r.orders[key].ID
			r.payments[key] = payment
		}
	}
	return payment, nil
}
func (r *distinctAccountRepository) FailCheckout(context.Context, string, string, time.Time) error {
	return nil
}
func (r *distinctAccountRepository) GetCheckoutProgress(_ context.Context, userID, key string) (*CheckoutProgress, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := r.key(userID, key)
	return &CheckoutProgress{Order: r.orders[k], Payment: r.payments[k], Attempt: r.attempts[k]}, nil
}
func (r *distinctAccountRepository) CancelAndRelease(context.Context, string, time.Time) error {
	return nil
}
func (r *distinctAccountRepository) GetProductIDsByPriceIDs(_ context.Context, ids []string) (map[string]string, error) {
	result := map[string]string{}
	for _, id := range ids {
		result[id] = "product-" + id
	}
	return result, nil
}
func (r *distinctAccountRepository) UserHasSentDeliveryForProduct(context.Context, string, string) (bool, error) {
	return false, nil
}
func (r *distinctAccountRepository) UserHasActiveOrderForProduct(context.Context, string, string, string) (bool, error) {
	return false, nil
}
func (r *distinctAccountRepository) FindDistinctAvailableAccounts(_ context.Context, _, userID string, _ int) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	count := int64(0)
	for _, account := range r.accounts {
		if !r.used[userID][account] {
			count++
		}
	}
	return count, nil
}
func (r *distinctAccountRepository) ReserveDistinctSlots(context.Context, CheckoutCommand, *domain.OrderItem, string, string, int, time.Time, time.Time) ([]domain.InventorySlot, error) {
	return nil, nil
}

func checkoutDistinctInput(key string, qty int) CheckoutInput {
	return CheckoutInput{
		UserID: "customer-1", IdempotencyKey: key,
		Items: []CheckoutItemInput{{ProductPriceID: "price-1", Quantity: qty}},
	}
}

func TestCheckoutQuantityTwoReservesTwoDistinctAccounts(t *testing.T) {
	repo := newDistinctAccountRepository("account-A", "account-B", "account-C")
	svc := NewCheckoutService(repo, &fakeCheckoutProvider{}, 15*time.Minute)

	result, err := svc.Checkout(context.Background(), checkoutDistinctInput("key-qty2", 2))
	if err != nil {
		t.Fatalf("checkout qty=2: %v", err)
	}
	slots := repo.reserved[result.Order.ID]
	if len(slots) != 2 {
		t.Fatalf("reserved %d accounts, want 2: %v", len(slots), slots)
	}
	if slots[0] == slots[1] {
		t.Fatalf("qty 2 got the same account twice: %v", slots)
	}
}

func TestCheckoutFailsWhenDistinctAccountsInsufficient(t *testing.T) {
	// One account with many empty slots is still only one distinct account.
	repo := newDistinctAccountRepository("account-A")
	svc := NewCheckoutService(repo, &fakeCheckoutProvider{}, 15*time.Minute)

	_, err := svc.Checkout(context.Background(), checkoutDistinctInput("key-insufficient", 2))
	var distinctErr *InsufficientDistinctAccountsError
	if !errors.As(err, &distinctErr) {
		t.Fatalf("error = %v, want InsufficientDistinctAccountsError", err)
	}
	if distinctErr.Available != 1 || distinctErr.Requested != 2 {
		t.Fatalf("error counts = %d/%d, want 1/2", distinctErr.Available, distinctErr.Requested)
	}
	if len(repo.orders) != 0 {
		t.Fatal("failed checkout left an order behind")
	}
}

func TestCheckoutRepeatPurchaseGetsUnusedAccount(t *testing.T) {
	repo := newDistinctAccountRepository("account-A", "account-B")
	svc := NewCheckoutService(repo, &fakeCheckoutProvider{}, 15*time.Minute)

	first, err := svc.Checkout(context.Background(), checkoutDistinctInput("first", 1))
	if err != nil {
		t.Fatalf("first checkout: %v", err)
	}
	second, err := svc.Checkout(context.Background(), checkoutDistinctInput("second", 1))
	if err != nil {
		t.Fatalf("repeat checkout with an unused account must succeed: %v", err)
	}
	if second.Order.ID == first.Order.ID {
		t.Fatal("repeat checkout replayed the first order")
	}
	firstAccount := repo.reserved[first.Order.ID][0]
	secondAccount := repo.reserved[second.Order.ID][0]
	if firstAccount == secondAccount {
		t.Fatalf("customer received %s twice", firstAccount)
	}
}

func TestCheckoutRepeatPurchaseFailsWhenAllAccountsUsed(t *testing.T) {
	repo := newDistinctAccountRepository("account-A", "account-B")
	svc := NewCheckoutService(repo, &fakeCheckoutProvider{}, 15*time.Minute)

	if _, err := svc.Checkout(context.Background(), checkoutDistinctInput("first", 1)); err != nil {
		t.Fatalf("first checkout: %v", err)
	}
	if _, err := svc.Checkout(context.Background(), checkoutDistinctInput("second", 1)); err != nil {
		t.Fatalf("second checkout: %v", err)
	}
	_, err := svc.Checkout(context.Background(), checkoutDistinctInput("third", 1))
	var distinctErr *InsufficientDistinctAccountsError
	if !errors.As(err, &distinctErr) {
		t.Fatalf("error = %v, want InsufficientDistinctAccountsError", err)
	}
	if distinctErr.Available != 0 {
		t.Fatalf("available = %d, want 0", distinctErr.Available)
	}
}

func TestCheckoutRetryIsIdempotentWithDistinctAccounts(t *testing.T) {
	repo := newDistinctAccountRepository("account-A", "account-B")
	svc := NewCheckoutService(repo, &fakeCheckoutProvider{}, 15*time.Minute)

	input := checkoutDistinctInput("same-key", 2)
	first, err := svc.Checkout(context.Background(), input)
	if err != nil {
		t.Fatalf("first checkout: %v", err)
	}
	retry, err := svc.Checkout(context.Background(), input)
	if err != nil {
		t.Fatalf("idempotent retry: %v", err)
	}
	if !retry.Replayed || retry.Order.ID != first.Order.ID {
		t.Fatalf("retry = %#v, want replay of %s", retry, first.Order.ID)
	}
	if len(repo.reserved[first.Order.ID]) != 2 {
		t.Fatal("retry mutated the original allocation")
	}
}
