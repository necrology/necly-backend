package service

import "errors"

var (
	ErrInvalidInput = errors.New("Input tidak valid")
	ErrUnauthorized = errors.New("Tidak terotorisasi")
	ErrForbidden    = errors.New("Akses ditolak")
	ErrNotFound     = errors.New("Data tidak ditemukan")
	ErrConflict     = errors.New("Terjadi konflik data")
	// ErrSelfRoleChange and ErrSelfDeactivate protect the admin's own account:
	// an operator must never lock themselves out of the dashboard by accident.
	ErrSelfRoleChange = errors.New("Admin tidak dapat menurunkan peran akunnya sendiri")
	ErrSelfDeactivate = errors.New("Admin tidak dapat menonaktifkan akunnya sendiri")
	ErrSelfDelete     = errors.New("Admin tidak dapat menghapus akunnya sendiri")
	// ErrLastAdmin is the final backstop: no request may leave the system with
	// zero active administrators.
	ErrLastAdmin        = errors.New("Tidak dapat menghapus atau menonaktifkan admin aktif terakhir")
	ErrEmailNotVerified = errors.New("Email belum diverifikasi. Silakan periksa kotak masuk atau spam Anda.")
	ErrAlreadyVerified  = errors.New("Email sudah diverifikasi. Silakan masuk menggunakan kata sandi Anda.")
	// ErrMailUnavailable is returned when production email delivery is not
	// configured. Token-bearing flows fail closed instead of falling back to a
	// log-only sender that would leak activation/reset links into server logs.
	ErrMailUnavailable = errors.New("Layanan email belum tersedia")
	ErrOutOfStock      = errors.New("Slot akun langganan tidak mencukupi atau sedang habis")
	// ErrInsufficientDistinctAccounts is returned when the requested quantity
	// exceeds the number of distinct inventory accounts that have available
	// slots and have not been used by this customer for the same product.
	// This enforces the business rule: qty N requires N different accounts.
	ErrInsufficientDistinctAccounts = errors.New("Stok akun berbeda tidak mencukupi. Tersedia {{available}} akun berbeda, Anda meminta {{requested}}")
	// Slot tidak bisa berdiri sendiri: barisnya wajib menunjuk satu akun induk
	// (inventory_slots.inventory_account_id NOT NULL), jadi akun produk harus
	// dibuat lebih dulu.
	ErrAccountRequired = errors.New("Buat akun inventaris untuk produk ini terlebih dahulu sebelum menambah slot")
	// ErrInventoryAccountUnavailable covers an account that is inactive or past
	// its expiry. It is separate from a full account so the dashboard can tell
	// the operator to reactivate the account instead of raising its limit.
	ErrInventoryAccountUnavailable = errors.New("Akun inventaris tidak aktif atau sudah kedaluwarsa")
	// ErrInventoryAccountMismatch rejects a slot request that names an account
	// belonging to another product.
	ErrInventoryAccountMismatch = errors.New("Akun inventaris bukan milik produk paket ini")
	// ErrSharingLimitExceeded is the capacity guard. It is enforced under a row
	// lock so two concurrent requests cannot exceed sharing_limit together.
	ErrSharingLimitExceeded = errors.New("Jumlah slot melebihi batas sharing akun inventaris")
	// ErrInventoryAccountNeedsReview is the legacy-data guard: an account whose
	// sharing_limit is above the five-user rule keeps its sold slots, but no
	// new slot may be added until an administrator lowers the limit.
	ErrInventoryAccountNeedsReview = errors.New("Akun inventaris melebihi batas 5 pengguna dan perlu ditinjau sebelum menambah slot")
	// ErrOTPNotConfigured means the account has no TOTP secret yet. It is a
	// conflict, not a server error: the admin can set the secret first.
	ErrOTPNotConfigured = errors.New("OTP belum dikonfigurasi untuk akun inventaris ini")
	// ErrOTPRateLimited is returned when one admin asks for too many codes for
	// the same account in a short window. The message never includes the code.
	ErrOTPRateLimited    = errors.New("Terlalu banyak permintaan kode OTP. Coba lagi sebentar lagi")
	ErrInvalidTransition = errors.New("Perubahan status pesanan tidak valid")
	// ErrOrderArchiveNotAllowed is returned for orders that can still be paid,
	// fulfilled, or delivered. Terminal orders may be archived by their owner.
	ErrOrderArchiveNotAllowed = errors.New("Pesanan aktif tidak dapat diarsipkan")
	// ErrInvalidPaymentEvent covers a callback whose fields are incomplete or
	// whose state cannot be mapped. It is rejected before any row is mutated.
	ErrInvalidPaymentEvent = errors.New("Notifikasi pembayaran tidak valid")
	// ErrPaymentMismatch means the callback's order, amount, currency or
	// provider payment identity does not match the stored payment. Processing
	// aborts in the same transaction, so a wrong notification cannot change state.
	ErrPaymentMismatch = errors.New("Notifikasi pembayaran tidak cocok dengan pesanan")
	// ErrInventoryAccountInUse protects slots that belong to a live order or
	// are currently reserved by a customer.
	ErrInventoryAccountInUse = errors.New("Akun inventaris masih terhubung ke pesanan atau slot yang dipesan")
	// ErrUnsupportedPaymentChannel is returned when the optional selector value
	// is not in the agreed enum. No order or provider call is created.
	ErrUnsupportedPaymentChannel = errors.New("Metode pembayaran tidak didukung")
	// ErrPaymentChannelNotEligible is reserved for a future server-side
	// method/duration rule. It is not applied until Q1 is approved.
	ErrPaymentChannelNotEligible = errors.New("Metode pembayaran tidak tersedia untuk durasi pesanan ini")
	// ErrOrderNotApproved protects account delivery: credentials may only be
	// decrypted and emailed after an administrator has moved the order to
	// processing (or a later fulfilment state). A paid webhook alone is not an
	// approval.
	ErrOrderNotApproved = errors.New("Pesanan belum disetujui admin untuk pengiriman akun")
	// ErrDeliveryNotFound means the delivery row does not belong to the named
	// order, which also keeps cross-order probing out of the detail endpoint.
	ErrDeliveryNotFound = errors.New("Status pengiriman tidak ditemukan")
	// ErrDeliveryAccountFull is returned when the selected account has no
	// remaining seat capacity (sharing_limit, hard-capped at five users).
	ErrDeliveryAccountFull = errors.New("Akun inventaris tidak memiliki slot tersisa")
	// ErrAccountUsedByCustomer blocks a manual account choice that would reuse
	// an account the buyer already received for the same product while another
	// unused account is still available.
	ErrAccountUsedByCustomer = errors.New("Akun sudah pernah dipakai pembeli ini untuk produk yang sama")
	// ErrProductAlreadySubscribed blocks a checkout when the buyer already has a
	// delivered (sent) delivery for the same product. This enforces the business
	// rule: one account Necly = one purchase per product. The definition of
	// "sudah berlangganan" is: the buyer has order_deliveries.status = 'sent' for
	// this product. Orders that are still pending payment or not yet delivered do
	// NOT count, otherwise a failed checkout would lock the user forever.
	ErrProductAlreadySubscribed = errors.New("Akun yang anda gunakan saat ini sudah berlangganan produk ini, silahkan pilih produk lain yang belum di order atau untuk melakukan transaksi lain silahkan gunakan akun lain")
	// ErrNoAlternativeAccount is the explicit all-accounts-used outcome. The
	// delivery must not fall back to the same account; an admin must add a new
	// account before sending.
	ErrNoAlternativeAccount = errors.New("Semua akun yang tersedia sudah pernah dipakai pembeli ini. Tambahkan akun baru terlebih dahulu")
	// ErrDeliveryAlreadySent protects a delivery that already emailed its
	// credentials. Replacing it is a separate action with its own audit trail.
	ErrDeliveryAlreadySent = errors.New("Akun sudah dikirim untuk pesanan ini")
	// ErrDeliveryNotSent is the inverse guard for replacement: there is no
	// delivered access to replace before the first email succeeds.
	ErrDeliveryNotSent = errors.New("Pengiriman akun belum berhasil; akun belum dapat diganti")
	// ErrAccountNotExpired blocks a replacement while the buyer's current access
	// window is still active, unless the admin explicitly approves a complaint.
	ErrAccountNotExpired = errors.New("Masa aktif akun lama belum berakhir")
	// ErrAccountNotChanged rejects a replacement that names the account the
	// buyer already has.
	ErrAccountNotChanged = errors.New("Akun pengganti harus berbeda dari akun yang sedang dipakai")
	// ErrDeliveryDurationUnavailable means the purchased item has no usable
	// duration, so the access window cannot be calculated without guessing.
	ErrDeliveryDurationUnavailable = errors.New("Durasi paket tidak tersedia; masa akses tidak dapat dihitung")
	// ErrDeliveryReplacementFailed is returned when the replacement email could
	// not be sent. The new account assignment is kept and the audit row records
	// the failure for operator follow-up.
	ErrDeliveryReplacementFailed = errors.New("Email akun pengganti gagal dikirim")
	// ErrProviderRotationRequired protects a delivered order from being
	// cancelled without rotating the provider password. Removing our slot is not
	// enough: the buyer already knows the old credentials.
	ErrProviderRotationRequired = errors.New("Ganti dulu kata sandi akun di platform dan konfirmasi rotasi sebelum mencabut akses")
	// ErrSharedAccessImpact means the account still has other active buyers. A
	// password rotation would sign them out too, so the operator must explicitly
	// acknowledge the impact before the cancellation proceeds.
	ErrSharedAccessImpact = errors.New("Akun masih dipakai pelanggan lain; konfirmasi dampak sebelum mengganti kata sandi")
	// ErrNewPasswordRequired means the request did not include the new provider
	// password for every delivered account. The password is written to the
	// encrypted inventory payload so the seat cannot be resold with the old one.
	ErrNewPasswordRequired = errors.New("Kata sandi baru wajib diisi untuk setiap akun yang sudah dikirim")
	// ErrCredentialRotationUnavailable means the service cannot persist the new
	// provider password. Access is left untouched rather than half-revoked.
	ErrCredentialRotationUnavailable = errors.New("Rotasi kata sandi akun belum tersedia")
)
