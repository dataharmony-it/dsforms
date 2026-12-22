package store

import "fmt"

// ListNotifyEmails returns a form's additional notification addresses in the
// order the operator added them. The primary address lives on the form itself.
func (s *Store) ListNotifyEmails(formID string) ([]string, error) {
	rows, err := s.conn().Query(
		"SELECT email FROM form_notify_emails WHERE form_id = ? ORDER BY id", formID,
	)
	if err != nil {
		return nil, fmt.Errorf("list notify emails: %w", err)
	}
	defer rows.Close()

	var emails []string
	for rows.Next() {
		var email string
		if err := rows.Scan(&email); err != nil {
			return nil, fmt.Errorf("list notify emails: %w", err)
		}
		emails = append(emails, email)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list notify emails: %w", err)
	}
	return emails, nil
}

// SetNotifyEmails replaces a form's additional addresses. Callers pass the
// complete new list; duplicates and the primary address are removed there.
func (s *Store) SetNotifyEmails(formID string, emails []string) error {
	tx, err := s.conn().Begin()
	if err != nil {
		return fmt.Errorf("set notify emails: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.Exec("DELETE FROM form_notify_emails WHERE form_id = ?", formID); err != nil {
		return fmt.Errorf("set notify emails: %w", err)
	}
	for _, email := range emails {
		if _, err := tx.Exec(
			"INSERT INTO form_notify_emails (form_id, email) VALUES (?, ?)", formID, email,
		); err != nil {
			return fmt.Errorf("set notify emails: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("set notify emails: %w", err)
	}
	return nil
}
