package handler_test

// NEC-270: begitu pembayaran sah, akses akun langsung dikirim. Email hanya
// notifikasi, jadi kegagalan kirim email tidak boleh membatalkan akses. Tes di
// file ini memakai PostgreSQL nyata dan hanya mengganti mailer serta provider
// pembayaran, sehingga alur webhook -> delivery -> email benar-benar dieksekusi.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/google/uuid"
	"github.com/necly/services/internal/domain"
	"github.com/necly/services/internal/handler"
	"github.com/necly/services/internal/migrate"
	"github.com/necly/services/internal/platform/mailer"
	"github.com/necly/services/internal/platform/testdb"
	"github.com/necly/services/internal/repository/gormrepo"
	"github.com/necly/services/internal/service"
	"gorm.io/gorm"
)

// nec270Mailer records attempts separately from successful sends so a failing
// transport can be simulated without losing the attempt count.
type nec270Mailer struct {
	mu        sync.Mutex
	sent      []mailer.Message
	attempted []mailer.Message
	err       error
}

func (m *nec270Mailer) Enabled() bool { return true }

func (m *nec270Mailer) Send(_ context.Context, msg mailer.Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.attempted = append(m.attempted, msg)
	if m.err != nil {
		return m.err
	}
	m.sent = append(m.sent, msg)
	return nil
}

func (m *nec270Mailer) sentCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.sent)
}

func (m *nec270Mailer) attemptedCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.attempted)
}

func (m *nec270Mailer) body(index int) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sent[index].Body
}

func (m *nec270Mailer) failWith(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.err = err
}

// nec270Provider is a signature-free stand-in for a payment gateway. The router
// select the provider from the URL, so VerifyWebhook just returns the fixture
// event.
type nec270Provider struct {
	event service.PaymentEvent
}

func (p *nec270Provider) Name() string { return "fake" }

func (p *nec270Provider) CreatePayment(context.Context, service.PaymentRequest) (*service.PaymentInitiation, error) {
	return nil, errors.New("nec270 fixture does not create payments")
}

func (p *nec270Provider) VerifyWebhook(map[string]string, []byte) (*service.PaymentEvent, error) {
	event := p.event
	return &event, nil
}

type nec270Fixture struct {
	db       *gorm.DB
	app      *fiber.App
	tokens   *service.TokenManager
	mail     *nec270Mailer
	provider *nec270Provider

	adminID string
	buyerID string
	orderID string
	itemID  string
	// accountIDs are the inventory accounts reserved for the order item, in
	// seeding order.
	accountIDs []string
	usernames  []string
}

type nec270Options struct {
	quantity int
	status   domain.OrderStatus
}

// newNEC270Fixture builds one order with its own reserved inventory and a
// pending payment row so a real webhook callback can settle it.
func newNEC270Fixture(t *testing.T, opts nec270Options) *nec270Fixture {
	t.Helper()
	if !testdb.Available() {
		t.Skip("DB_HOST/DB_USER not set; skipping PostgreSQL integration test")
	}
	db, cleanup, err := testdb.Open()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	migrations, err := filepath.Abs(filepath.Join("..", "..", "migrations"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrate.Run(context.Background(), db, migrate.Options{Dir: migrations}); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	if opts.quantity <= 0 {
		opts.quantity = 1
	}
	if opts.status == "" {
		opts.status = domain.OrderPending
	}

	now := time.Now().UTC()
	fixture := &nec270Fixture{
		db:      db,
		mail:    &nec270Mailer{},
		adminID: uuid.NewString(),
		buyerID: uuid.NewString(),
		orderID: uuid.NewString(),
		itemID:  uuid.NewString(),
	}
	verifiedAt := now
	for _, user := range []*domain.User{
		{ID: fixture.adminID, Email: "nec270.admin@example.test", Name: "NEC270 Admin", PasswordHash: "x", Role: domain.RoleAdmin, Active: true, CreatedAt: now, UpdatedAt: now},
		{ID: fixture.buyerID, Email: "nec270.buyer@example.test", Name: "NEC270 Buyer", PasswordHash: "x", Role: domain.RoleCustomer, Active: true, EmailVerifiedAt: &verifiedAt, CreatedAt: now, UpdatedAt: now},
	} {
		if err := db.Create(user).Error; err != nil {
			t.Fatalf("seed user: %v", err)
		}
	}

	categoryID, productID, durationID, priceID := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	if err := db.Create(&domain.Category{ID: categoryID, Name: "Streaming Video", Slug: "nec270-video-" + categoryID[:8], Active: true, CreatedAt: now, UpdatedAt: now}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&domain.Product{ID: productID, CategoryID: categoryID, Name: "Netflix Premium", Slug: "nec270-netflix-" + productID[:8], Active: true, CreatedAt: now, UpdatedAt: now}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&domain.ProductDuration{ID: durationID, Name: "1 Bulan", Days: 30, CreatedAt: now, UpdatedAt: now}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&domain.ProductPrice{ID: priceID, ProductID: productID, DurationID: durationID, Amount: 150000, Currency: "IDR", Active: true, CreatedAt: now, UpdatedAt: now}).Error; err != nil {
		t.Fatal(err)
	}

	cipher, err := service.NewCredentialCipher(base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")))
	if err != nil {
		t.Fatal(err)
	}

	total := int64(150000 * opts.quantity)
	if err := db.Create(&domain.Order{
		ID: fixture.orderID, Number: "ORD-NEC270-" + fixture.orderID[:8], UserID: fixture.buyerID,
		Status: opts.status, Subtotal: total, Total: total, Currency: "IDR",
		PaymentDueAt: now.Add(time.Hour), IdempotencyKey: "nec270-" + fixture.orderID[:8],
		CreatedAt: now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&domain.OrderItem{
		ID: fixture.itemID, OrderID: fixture.orderID, ProductPriceID: priceID, ProductName: "Netflix Premium",
		DurationName: "1 Bulan", UnitPrice: 150000, Quantity: opts.quantity, DeviceCount: 1,
		LineTotal: total,
	}).Error; err != nil {
		t.Fatal(err)
	}

	// One inventory account per purchased quantity: NEC-256 requires qty N to be
	// backed by N distinct accounts, never N slots on the same account.
	for index := 0; index < opts.quantity; index++ {
		username := "nec270-buyer-" + string(rune('a'+index)) + "@example.test"
		sealed, err := cipher.Encrypt([]byte(username + ":secret-pass-" + string(rune('a'+index))))
		if err != nil {
			t.Fatal(err)
		}
		accountID := uuid.NewString()
		if err := db.Create(&domain.InventoryAccount{
			ID: accountID, ProductID: productID, Label: "Akun NEC270 " + string(rune('A'+index)),
			EncryptedCredentials: sealed, Status: "active", SharingLimit: 5, CreatedAt: now, UpdatedAt: now,
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&domain.InventorySlot{
			ID: uuid.NewString(), InventoryAccountID: accountID, ProductPriceID: priceID,
			Status: "reserved", ReservedBy: &fixture.buyerID, OrderItemID: &fixture.itemID,
			CreatedAt: now, UpdatedAt: now,
		}).Error; err != nil {
			t.Fatal(err)
		}
		fixture.accountIDs = append(fixture.accountIDs, accountID)
		fixture.usernames = append(fixture.usernames, username)
	}

	providerPaymentID := "nec270-pay-" + uuid.NewString()
	if err := db.Create(&domain.Payment{
		ID: uuid.NewString(), OrderID: fixture.orderID, Provider: "fake",
		ProviderPaymentID: providerPaymentID, Status: "pending", Amount: total,
		CreatedAt: now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatal(err)
	}
	fixture.provider = &nec270Provider{event: service.PaymentEvent{
		ID:                "nec270-evt-" + fixture.orderID[:8],
		Provider:          "fake",
		ProviderPaymentID: providerPaymentID,
		OrderID:           fixture.orderID,
		Status:            "paid",
		Amount:            total,
		Currency:          "IDR",
		PaidAt:            now,
		Raw:               []byte(`{"fixture":"nec270"}`),
	}}

	store := gormrepo.NewStore(db)
	tokens, err := service.NewTokenManager("test-jwt-secret-that-has-at-least-32-bytes", "necly", 15*time.Minute, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	fixture.tokens = tokens
	authSvc := service.NewAuthService(store, service.NewPasswordHasher(4), tokens, service.AuthSettings{})
	adminOrderSvc := service.NewAdminOrderService(store)
	deliverySvc := service.NewOrderDeliveryService(store, store, cipher, fixture.mail, store)
	registry := service.NewPaymentProviderRegistry()
	registry.Register("fake", fixture.provider)
	webhookSvc := service.NewWebhookService(store, registry)

	router := handler.NewRouter(
		authSvc,
		nil, nil, nil, webhookSvc,
		service.NewOrderService(store, store, store),
		nil, nil, nil, nil,
		adminOrderSvc,
		nil, nil,
		tokens, cipher, nil, nil, nil,
	)
	router.SetDeliveryService(deliverySvc)
	fixture.app = fiber.New()
	router.Register(fixture.app)
	return fixture
}

func (f *nec270Fixture) call(t *testing.T, method, token, target, body string) (int, []byte) {
	t.Helper()
	req := httptest.NewRequest(method, target, bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := f.app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, payload
}

func (f *nec270Fixture) accessToken(t *testing.T, userID string, role domain.UserRole) string {
	t.Helper()
	now := time.Now().UTC()
	sessionID := uuid.NewString()
	store := gormrepo.NewStore(f.db)
	if err := store.SaveRefreshToken(context.Background(), &domain.RefreshToken{
		ID: sessionID, UserID: userID, TokenHash: uuid.NewString(), ExpiresAt: now.Add(time.Hour), CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	token, err := f.tokens.IssueAccess(userID, string(role), sessionID)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// sendWebhook posts the fixture payment callback through the real route.
func (f *nec270Fixture) sendWebhook(t *testing.T, eventID string) (int, []byte) {
	t.Helper()
	f.provider.event.ID = eventID
	return f.call(t, http.MethodPost, "", "/api/v1/webhooks/fake", `{"fixture":"nec270"}`)
}

func (f *nec270Fixture) deliveries(t *testing.T) []domain.OrderDelivery {
	t.Helper()
	var rows []domain.OrderDelivery
	if err := f.db.Where("order_id = ?", f.orderID).Order("created_at ASC").Find(&rows).Error; err != nil {
		t.Fatalf("load deliveries: %v", err)
	}
	return rows
}

func (f *nec270Fixture) orderStatus(t *testing.T) domain.OrderStatus {
	t.Helper()
	var order domain.Order
	if err := f.db.Where("id = ?", f.orderID).First(&order).Error; err != nil {
		t.Fatalf("load order: %v", err)
	}
	return order.Status
}

type nec270AccessResponse struct {
	Items []struct {
		OrderItemID  string `json:"order_item_id"`
		ProductName  string `json:"product_name"`
		AccountEmail string `json:"account_email"`
		AccountLabel string `json:"account_label"`
	} `json:"items"`
	OTPInboxReady bool `json:"otp_inbox_ready"`
}

// TestNEC270PaidWebhookAutoDeliversAccessOnce proves the payment callback alone
// releases access, moves the order into fulfilment, and stays idempotent when
// the provider retries the same or a later callback.
func TestNEC270PaidWebhookAutoDeliversAccessOnce(t *testing.T) {
	fixture := newNEC270Fixture(t, nec270Options{})

	status, payload := fixture.sendWebhook(t, "nec270-evt-paid-1")
	if status != fiber.StatusOK {
		t.Fatalf("webhook = %d %s", status, payload)
	}
	if !strings.Contains(string(payload), `"processed":true`) {
		t.Fatalf("webhook body = %s, want processed true", payload)
	}

	deliveries := fixture.deliveries(t)
	if len(deliveries) != 1 {
		t.Fatalf("deliveries = %d, want 1", len(deliveries))
	}
	if deliveries[0].Status != domain.DeliverySent || deliveries[0].SentAt == nil {
		t.Fatalf("delivery after paid webhook = %#v, want sent with sent_at", deliveries[0])
	}
	if fixture.mail.sentCount() != 1 {
		t.Fatalf("emails = %d, want 1", fixture.mail.sentCount())
	}
	body := fixture.mail.body(0)
	for _, want := range []string{"ORD-NEC270-", fixture.usernames[0], "secret-pass-a"} {
		if !strings.Contains(body, want) {
			t.Errorf("email missing %q", want)
		}
	}
	// The paid order is promoted out of "paid" into fulfilment. Because this
	// order only has one item and it is now delivered, the post-delivery sync
	// advances it all the way to "delivered" - the same result the admin
	// approval path produces.
	if got := fixture.orderStatus(t); got != domain.OrderDelivered {
		t.Fatalf("order status = %s, want delivered", got)
	}

	// The buyer can already read the access even though nothing else happened.
	customer := fixture.accessToken(t, fixture.buyerID, domain.RoleCustomer)
	status, payload = fixture.call(t, http.MethodGet, customer, "/api/v1/orders/"+fixture.orderID+"/account-access", "")
	if status != fiber.StatusOK {
		t.Fatalf("account access = %d %s", status, payload)
	}
	var access nec270AccessResponse
	if err := json.Unmarshal(payload, &access); err != nil {
		t.Fatal(err)
	}
	if len(access.Items) != 1 || access.Items[0].AccountEmail != fixture.usernames[0] {
		t.Fatalf("access items = %#v, want one item for %s", access.Items, fixture.usernames[0])
	}

	// Exact replay of the same provider event: acknowledged, no second send.
	status, payload = fixture.sendWebhook(t, "nec270-evt-paid-1")
	if status != fiber.StatusOK {
		t.Fatalf("replay webhook = %d %s", status, payload)
	}
	// A fresh event id for an already-processed payment must not send either.
	if status, payload = fixture.sendWebhook(t, "nec270-evt-paid-2"); status != fiber.StatusOK {
		t.Fatalf("second webhook = %d %s", status, payload)
	}
	if fixture.mail.sentCount() != 1 {
		t.Fatalf("retries sent %d emails, want still 1", fixture.mail.sentCount())
	}
	if deliveries := fixture.deliveries(t); len(deliveries) != 1 || deliveries[0].Status != domain.DeliverySent {
		t.Fatalf("retries created new delivery state: %#v", deliveries)
	}

	// The send has to be auditable even though no human approved it: the actor
	// is not a user row, so the identity is carried in the metadata instead of
	// being dropped by the uuid column.
	var audits []domain.AuditLog
	if err := fixture.db.Where("action = ? AND resource_id = ?", service.AuditOrderDeliverySent, fixture.orderID).Find(&audits).Error; err != nil {
		t.Fatalf("load audit logs: %v", err)
	}
	if len(audits) != 1 {
		t.Fatalf("delivery_sent audit rows = %d, want 1", len(audits))
	}
	if audits[0].ActorUserID != nil {
		t.Fatalf("system actor stored as user id %q, want null", *audits[0].ActorUserID)
	}
	if !strings.Contains(string(audits[0].Metadata), "system:webhook") {
		t.Fatalf("audit metadata = %s, want the system actor reference", audits[0].Metadata)
	}
}

// TestNEC270EmailFailureKeepsAccessAndResendSends proves the mailer is only a
// notification channel: access survives a transport failure and the operator
// can resend the email later without touching the access window.
func TestNEC270EmailFailureKeepsAccessAndResendSends(t *testing.T) {
	fixture := newNEC270Fixture(t, nec270Options{})
	fixture.mail.failWith(errors.New("smtp unavailable"))

	if status, payload := fixture.sendWebhook(t, "nec270-evt-fail-1"); status != fiber.StatusOK {
		t.Fatalf("webhook = %d %s", status, payload)
	}

	deliveries := fixture.deliveries(t)
	if len(deliveries) != 1 {
		t.Fatalf("deliveries = %d, want 1", len(deliveries))
	}
	if deliveries[0].Status != domain.DeliverySent || deliveries[0].SentAt == nil {
		t.Fatalf("delivery after mailer failure = %#v, want sent", deliveries[0])
	}
	if deliveries[0].ErrorCode != nil {
		t.Fatalf("delivery error_code = %v, want nil", *deliveries[0].ErrorCode)
	}
	if fixture.mail.attemptedCount() != 1 || fixture.mail.sentCount() != 0 {
		t.Fatalf("mail attempts/sent = %d/%d, want 1/0", fixture.mail.attemptedCount(), fixture.mail.sentCount())
	}
	// The access window is anchored on activation, not on the email.
	var slot domain.InventorySlot
	if err := fixture.db.Where("order_item_id = ?", fixture.itemID).First(&slot).Error; err != nil {
		t.Fatalf("load slot: %v", err)
	}
	if slot.AccessExpiresAt == nil {
		t.Fatal("access window was not activated")
	}
	accessExpiresAt := *slot.AccessExpiresAt

	// Customer access stays available despite the failed email.
	customer := fixture.accessToken(t, fixture.buyerID, domain.RoleCustomer)
	status, payload := fixture.call(t, http.MethodGet, customer, "/api/v1/orders/"+fixture.orderID+"/account-access", "")
	if status != fiber.StatusOK {
		t.Fatalf("account access after email failure = %d %s", status, payload)
	}
	var access nec270AccessResponse
	if err := json.Unmarshal(payload, &access); err != nil {
		t.Fatal(err)
	}
	if len(access.Items) != 1 || access.Items[0].AccountEmail != fixture.usernames[0] {
		t.Fatalf("access items = %#v, want one item", access.Items)
	}

	// Operator resend: the explicit endpoint is the fallback for a lost email.
	fixture.mail.failWith(nil)
	admin := fixture.accessToken(t, fixture.adminID, domain.RoleAdmin)
	target := "/api/v1/admin/orders/" + fixture.orderID + "/deliveries/" + deliveries[0].ID + "/resend"
	if status, payload = fixture.call(t, http.MethodPost, admin, target, "{}"); status != fiber.StatusOK {
		t.Fatalf("resend = %d %s", status, payload)
	}
	if fixture.mail.sentCount() != 1 {
		t.Fatalf("emails after resend = %d, want 1", fixture.mail.sentCount())
	}
	// Calling it again is safe: one email per call, no extra delivery or window.
	if status, payload = fixture.call(t, http.MethodPost, admin, target, "{}"); status != fiber.StatusOK {
		t.Fatalf("second resend = %d %s", status, payload)
	}
	if fixture.mail.sentCount() != 2 {
		t.Fatalf("emails after second resend = %d, want 2", fixture.mail.sentCount())
	}
	if deliveries := fixture.deliveries(t); len(deliveries) != 1 || deliveries[0].Status != domain.DeliverySent {
		t.Fatalf("resend changed the delivery ledger: %#v", deliveries)
	}
	if err := fixture.db.Where("order_item_id = ?", fixture.itemID).First(&slot).Error; err != nil {
		t.Fatalf("reload slot: %v", err)
	}
	if slot.AccessExpiresAt == nil || !slot.AccessExpiresAt.Equal(accessExpiresAt) {
		t.Fatalf("resend moved the access window: %v -> %v", accessExpiresAt, slot.AccessExpiresAt)
	}
}

// TestNEC270AutoDeliverQtyTwoUsesDistinctAccounts proves a quantity of two is
// fulfilled by two different accounts, not two slots of one account.
func TestNEC270AutoDeliverQtyTwoUsesDistinctAccounts(t *testing.T) {
	fixture := newNEC270Fixture(t, nec270Options{quantity: 2})

	if status, payload := fixture.sendWebhook(t, "nec270-evt-qty2-1"); status != fiber.StatusOK {
		t.Fatalf("webhook = %d %s", status, payload)
	}
	deliveries := fixture.deliveries(t)
	if len(deliveries) != 1 || deliveries[0].Status != domain.DeliverySent {
		t.Fatalf("deliveries = %#v, want one sent", deliveries)
	}
	if fixture.mail.sentCount() != 1 {
		t.Fatalf("emails = %d, want 1", fixture.mail.sentCount())
	}
	body := fixture.mail.body(0)
	for _, want := range fixture.usernames {
		if !strings.Contains(body, want) {
			t.Errorf("email missing account %q", want)
		}
	}

	var slots []domain.InventorySlot
	if err := fixture.db.Where("order_item_id = ?", fixture.itemID).Find(&slots).Error; err != nil {
		t.Fatalf("load slots: %v", err)
	}
	seen := make(map[string]bool, len(slots))
	for _, slot := range slots {
		seen[slot.InventoryAccountID] = true
	}
	if len(slots) != 2 || len(seen) != 2 {
		t.Fatalf("slots = %d on %d accounts, want 2 distinct accounts", len(slots), len(seen))
	}
}
