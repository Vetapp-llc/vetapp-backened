package services

import (
	"encoding/json"
	"errors"

	"gorm.io/gorm"
)

type AppleNotification struct {
	ID         string `json:"notificationUUID"`
	Type       string `json:"notificationType"`
	SignedDate int64  `json:"signedDate"`
	Data       struct {
		BundleID          string `json:"bundleId"`
		Environment       string `json:"environment"`
		AppAppleID        int64  `json:"appAppleId"`
		SignedTransaction string `json:"signedTransactionInfo"`
	} `json:"data"`
}

func VerifyAppleNotification(signed string) (*AppleNotification, error) {
	payload, err := verifyAppleSignedPayload(signed)
	if err != nil {
		return nil, err
	}
	var notification AppleNotification
	if err := json.Unmarshal(payload, &notification); err != nil ||
		notification.ID == "" || notification.Type == "" {
		return nil, errors.New("invalid App Store notification")
	}
	return &notification, nil
}

var ErrRefundedAppleTransaction = errors.New("Apple transaction has a recorded revocation")

func LockAppleTransaction(tx *gorm.DB, info *AppleTransactionInfo) error {
	key := "apple:" + info.Environment + ":" + info.TransactionID
	return tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?::text, 0))", key).Error
}

func RecordAppleRefund(db *gorm.DB, event *AppleNotification, info *AppleTransactionInfo) error {
	return db.Transaction(func(tx *gorm.DB) error {
		if err := LockAppleTransaction(tx, info); err != nil {
			return err
		}
		return tx.Exec(`
			INSERT INTO vetapp_private.apple_transaction_refunds AS stored
				(environment, transaction_id, notification_id, signed_at_ms, revoked)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (environment, transaction_id) DO UPDATE SET
				notification_id = EXCLUDED.notification_id,
				signed_at_ms = EXCLUDED.signed_at_ms,
				revoked = EXCLUDED.revoked
			WHERE stored.signed_at_ms < EXCLUDED.signed_at_ms
				OR (stored.signed_at_ms = EXCLUDED.signed_at_ms AND EXCLUDED.revoked AND NOT stored.revoked)
		`, info.Environment, info.TransactionID, event.ID, event.SignedDate, event.Type != "REFUND_REVERSED").Error
	})
}

func CheckAppleRefund(tx *gorm.DB, info *AppleTransactionInfo) error {
	var revoked bool
	err := tx.Raw(`
		SELECT COALESCE((SELECT revoked FROM vetapp_private.apple_transaction_refunds
			WHERE environment = ? AND transaction_id = ?), false)
	`, info.Environment, info.TransactionID).Scan(&revoked).Error
	if err != nil {
		return err
	}
	if revoked {
		return ErrRefundedAppleTransaction
	}
	return nil
}
