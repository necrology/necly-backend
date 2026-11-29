package service

import "github.com/necly/services/internal/domain"

// EffectiveSharingLimit is the hard cap used by every capacity calculation.
// A legacy account above MaxSharingLimit keeps its existing slots, but its
// headroom is computed against five, never against the stored higher value.
func EffectiveSharingLimit(sharingLimit int) int {
	if sharingLimit > MaxSharingLimit {
		return MaxSharingLimit
	}
	if sharingLimit < 1 {
		return 1
	}
	return sharingLimit
}

// ApplyAccountCapacityFields derives the capacity fields exposed on every admin
// inventory account response from the counters read from inventory_slots.
//
// NEC-258: RemainingSlots is the legacy total headroom (available slots plus
// slots that may still be created). Operators must read SellableSlots for what
// can actually be sold and CreatableSlots for how many rows may still be
// inserted. Keeping the three numbers separate prevents a zero-slot account
// from looking like five sellable seats.
func ApplyAccountCapacityFields(account *domain.InventoryAccount) {
	limit := EffectiveSharingLimit(account.SharingLimit)

	remaining := limit - (account.TotalSlots - account.AvailableSlots)
	if remaining < 0 {
		remaining = 0
	}
	creatable := limit - account.TotalSlots
	if creatable < 0 {
		creatable = 0
	}
	sellable := account.AvailableSlots
	if sellable < 0 {
		sellable = 0
	}

	account.RemainingSlots = remaining
	account.SellableSlots = sellable
	account.CreatableSlots = creatable
	account.CanCreateSlots = creatable > 0
	account.HasSlots = account.TotalSlots > 0
}
