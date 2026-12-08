package store

import (
	"database/sql"
	"fmt"
	"strings"
)

// oldTaskBuilderSDK is the setting from before task #309: the SDK a part
// with no SDK of its own was built on ("" read as claude). Its successor,
// the builder mode, lives under another key, so this value is never read
// as "Always Antigravity".
const oldTaskBuilderSDK = "task_builder_sdk"

// migratePartFilerSDK adds task_parts.filer_sdk, the SDK of the session that
// filed a part. In the same transaction, and so exactly once (a second run
// finds the column and does nothing), every part not started yet with no SDK
// of its own is given the old setting's SDK as its filer, so a waiting task
// still builds where it would have before; then the old setting is removed,
// which leaves the new mode at its default, Same as the filer.
func migratePartFilerSDK(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("migrate task_parts.filer_sdk: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	_, err = tx.Exec(`ALTER TABLE task_parts ADD COLUMN filer_sdk TEXT DEFAULT ''`)
	if err != nil && strings.Contains(err.Error(), "duplicate column name") {
		return nil
	}
	if err != nil {
		return fmt.Errorf("migrate task_parts.filer_sdk: %w", err)
	}
	if err := backfillFilerSDK(tx); err != nil {
		return fmt.Errorf("migrate task_parts.filer_sdk: %w", err)
	}
	return tx.Commit()
}

// backfillFilerSDK gives the parts that wait the old setting's SDK as their
// filer and removes the old setting.
func backfillFilerSDK(tx *sql.Tx) error {
	var old string
	err := tx.QueryRow(`SELECT value FROM settings WHERE key=?`, oldTaskBuilderSDK).Scan(&old)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	// The old setting was validated on save; a value it never took leaves
	// the waiting parts' filer empty, which reads as Claude.
	sdk := NormalizeSDK(strings.TrimSpace(old))
	if !ValidSDK(sdk) {
		sdk = ""
	}
	if _, err := tx.Exec(`UPDATE task_parts SET filer_sdk=?
WHERE COALESCE(started_at,0)=0 AND COALESCE(sdk,'')=''`, sdk); err != nil {
		return err
	}
	_, err = tx.Exec(`DELETE FROM settings WHERE key=?`, oldTaskBuilderSDK)
	return err
}
