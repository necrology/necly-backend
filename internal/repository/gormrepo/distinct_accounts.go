package gormrepo

// distinctAccountNotUsedByCustomerSQL returns the correlated NOT EXISTS clause
// that marks an inventory account as unavailable to a customer. An account is
// "used" when any live slot on it is owned or reserved by that customer for
// the same product. Cancelled/refunded/expired orders do not block a new
// checkout, and a sent delivery is NOT required: a pending or processing order
// already occupies the physical account.
//
// productExpr must be a trusted SQL expression (a placeholder or a column
// reference), never user input. Callers pass (userID, userID[, productID]) as
// the binding arguments in the same order as the placeholders appear.
func distinctAccountNotUsedByCustomerSQL(productExpr string) string {
	return "NOT EXISTS (" +
		"SELECT 1 FROM inventory_slots s2 " +
		"JOIN order_items oi2 ON oi2.id = s2.order_item_id " +
		"JOIN orders o2 ON o2.id = oi2.order_id " +
		"JOIN product_prices pp2 ON pp2.id = oi2.product_price_id " +
		"WHERE s2.inventory_account_id = sl.inventory_account_id " +
		"AND s2.status <> 'released' " +
		"AND (o2.user_id = ? OR s2.reserved_by = ?) " +
		"AND o2.status NOT IN ('cancelled', 'refunded', 'expired') " +
		"AND pp2.product_id = " + productExpr +
		")"
}
