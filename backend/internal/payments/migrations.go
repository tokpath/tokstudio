// Package payments preserves the immutable schema history for in-place upgrades.
package payments

import (
	"embed"
	"io/fs"
)

//go:embed schema.sql zz_refund_executions.sql zz_refund_fact_bindings.sql zz_supported_assets.sql zz_refund_closures.sql zzz_receipt_valuations.sql zzzz_receipt_fact_recovery.sql zzzzz_native_settlement.sql zzzzzz_payment_quotes.sql zzzzzzz_shared_payment_methods.sql zzzzzzzz_method_catalog.sql zzzzzzzzz_method_capabilities.sql zzzzzzzzzz_simple_withdrawals.sql zzzzzzzzzzz_fx_refresh_interval.sql
//go:embed zzzzzzzzzzzz_order_payment_indexes.sql
//go:embed zzzzzzzzzzzzz_refund_callback_recovery.sql
//go:embed zzzzzzzzzzzzzz_kvoucher_checkout_claim.sql
//go:embed zzzzzzzzzzzzzzz_kvoucher_terminal_status.sql
//go:embed zzzzzzzzzzzzzzzz_kvoucher_review.sql
//go:embed zzzzzzzzzzzzzzzzz_order_receipt_verification.sql
//go:embed zzzzzzzzzzzzzzzzzz_kvoucher_order_no.sql
var migrationFS embed.FS

func Migrations() (string, fs.FS) { return "payments", migrationFS }
