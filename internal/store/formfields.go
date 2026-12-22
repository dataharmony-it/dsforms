package store

import (
	"encoding/json"
	"fmt"
	"log"
	"sort"
)

// encodeIgnoredFields stores an exact-name list as JSON. Empty encodes to ""
// so a form with no overrides keeps the legacy schema value.
func encodeIgnoredFields(fields []string) string {
	if len(fields) == 0 {
		return ""
	}
	b, err := json.Marshal(fields)
	if err != nil {
		// []string cannot fail to marshal, but never store a partial value.
		log.Printf("warning: encode ignored fields: %v", err)
		return ""
	}
	return string(b)
}

// decodeIgnoredFields reads the stored list. Malformed JSON is a log line and
// an empty list, never a failed read: a bad override must not stop a form page
// or a submission from being served.
func decodeIgnoredFields(raw string) []string {
	if raw == "" {
		return nil
	}
	var fields []string
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		log.Printf("warning: failed to unmarshal ignored fields: %v", err)
		return nil
	}
	return fields
}

// FormFieldKeys returns the sorted field names observed in a form's stored
// submissions. It is what the admin UI offers as candidates for per-field spam
// exclusions — dsforms has no form schema, so observed payloads are the only
// source of names. json_valid keeps one corrupt row from breaking the page.
func (s *Store) FormFieldKeys(formID string) ([]string, error) {
	rows, err := s.conn().Query(`
		SELECT DISTINCT je.key
		FROM submissions s, json_each(s.data) je
		WHERE s.form_id = ? AND json_valid(s.data)
		ORDER BY je.key`, formID)
	if err != nil {
		return nil, fmt.Errorf("form field keys: %w", err)
	}
	defer rows.Close()

	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, fmt.Errorf("form field keys: %w", err)
		}
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("form field keys: %w", err)
	}
	sort.Strings(keys)
	return keys, nil
}
