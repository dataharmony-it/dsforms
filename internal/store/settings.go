package store

import (
	"errors"
	"fmt"
)

// GetSetting returns a stored instance setting. found is false when the key is
// absent, which callers use to distinguish "operator has not configured this"
// from "operator set it to the empty string" (the latter must still win over
// the environment).
func (s *Store) GetSetting(key string) (string, bool, error) {
	var value string
	err := s.conn().QueryRow("SELECT value FROM settings WHERE key = ?", key).Scan(&value)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("get setting %s: %w", key, err)
	}
	return value, true, nil
}

// GetSettings returns all instance settings in one query. The mailer calls
// this per send so an admin save takes effect without a restart.
func (s *Store) GetSettings() (map[string]string, error) {
	rows, err := s.conn().Query("SELECT key, value FROM settings")
	if err != nil {
		return nil, fmt.Errorf("list settings: %w", err)
	}
	defer rows.Close()

	out := make(map[string]string)
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return nil, fmt.Errorf("list settings: %w", err)
		}
		out[key] = value
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list settings: %w", err)
	}
	return out, nil
}

// DeleteSetting removes a setting so the environment value applies again.
func (s *Store) DeleteSetting(key string) error {
	if _, err := s.conn().Exec("DELETE FROM settings WHERE key = ?", key); err != nil {
		return fmt.Errorf("delete setting %s: %w", key, err)
	}
	return nil
}

// SetSetting inserts or replaces one instance setting.
func (s *Store) SetSetting(key, value string) error {
	_, err := s.conn().Exec(
		"INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value",
		key, value,
	)
	if err != nil {
		return fmt.Errorf("set setting %s: %w", key, err)
	}
	return nil
}
