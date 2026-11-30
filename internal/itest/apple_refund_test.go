package itest

import (
	"errors"
	"testing"

	"vetapp-backend/internal/services"
)

func TestAppleRefundEventsAreOrderedAndEnvironmentScoped(t *testing.T) {
	transaction := &services.AppleTransactionInfo{
		TransactionID: "fixture-refund-1", Environment: "Production",
	}
	must(t, db.Exec("DELETE FROM vetapp_private.apple_transaction_refunds WHERE transaction_id = ?", transaction.TransactionID).Error)
	t.Cleanup(func() {
		db.Exec("DELETE FROM vetapp_private.apple_transaction_refunds WHERE transaction_id = ?", transaction.TransactionID)
	})

	save := func(kind string, signedAt int64) {
		t.Helper()
		event := &services.AppleNotification{ID: kind, Type: kind, SignedDate: signedAt}
		must(t, services.RecordAppleRefund(db, event, transaction))
	}
	save("REFUND", 150)
	save("REFUND", 150)
	save("REFUND_REVERSED", 125)
	if err := services.CheckAppleRefund(db, transaction); !errors.Is(err, services.ErrRefundedAppleTransaction) {
		t.Fatalf("refund state was overwritten by an older event: %v", err)
	}

	sandbox := *transaction
	sandbox.Environment = "Sandbox"
	must(t, services.CheckAppleRefund(db, &sandbox))

	save("REFUND_REVERSED", 200)
	save("REFUND", 150)
	must(t, services.CheckAppleRefund(db, transaction))
}
