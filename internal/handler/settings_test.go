package handler

import (
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/barancezayirli/dsforms/internal/store"
)

func newSettingsHandler(t *testing.T) *SettingsHandler {
	t.Helper()
	s, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	return &SettingsHandler{
		Store: s,
		Base: Base{
			Nav: s, SecretKey: testSecretKey, Templates: realTemplates(t),
		},
		Env: SettingsEnv{CORSOrigins: "https://env.example", SMTPHost: "envsmtp", SMTPPort: 587},
	}
}

func postSettings(t *testing.T, h *SettingsHandler, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", "/admin/settings", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.SaveSettings(rec, req)
	return rec
}

func TestSaveSettingsStoresOverrides(t *testing.T) {
	t.Parallel()
	h := newSettingsHandler(t)
	form := url.Values{
		"cors_origins": {"https://a.example,https://b.example"},
		"smtp_host":    {"smtp.example.com"},
		"smtp_port":    {"465"},
		"smtp_tls":     {"implicit"},
		"smtp_from":    {"DSForms <noreply@example.com>"},
	}
	postSettings(t, h, form)

	for key, want := range map[string]string{
		"cors_origins": "https://a.example,https://b.example",
		"smtp_host":    "smtp.example.com",
		"smtp_port":    "465",
		"smtp_tls":     "implicit",
		"smtp_from":    "DSForms <noreply@example.com>",
	} {
		got, found, err := h.Store.GetSetting(key)
		if err != nil || !found || got != want {
			t.Errorf("%s = (%q,%t,%v), want %q", key, got, found, err, want)
		}
	}
}

func TestSaveSettingsValidates(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, key, value, wantBody string
	}{
		{"bad cors", "cors_origins", "not-a-url", "Each origin must be a full http(s) URL"},
		{"star cors", "cors_origins", "*", "Each origin must be a full http(s) URL"},
		{"bad port", "smtp_port", "99999", "between 1 and 65535"},
		{"bad tls", "smtp_tls", "banana", "SMTP TLS mode"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newSettingsHandler(t)
			rec := postSettings(t, h, url.Values{tc.key: {tc.value}})
			if rec.Code == 302 {
				t.Fatal("invalid settings were saved and redirected")
			}
			if !strings.Contains(rec.Body.String(), tc.wantBody) {
				t.Errorf("body %q does not contain %q", rec.Body.String(), tc.wantBody)
			}
		})
	}
}

func TestSaveSettingsRemovesOrigins(t *testing.T) {
	t.Parallel()
	h := newSettingsHandler(t)
	postSettings(t, h, url.Values{"cors_origins": {"https://a.example", "https://b.example"}})
	// Clicking Remove drops the row client-side, so only the surviving input posts.
	postSettings(t, h, url.Values{"cors_origins": {"https://a.example", ""}})
	got, found, err := h.Store.GetSetting("cors_origins")
	if err != nil || !found || got != "https://a.example" {
		t.Fatalf("cors_origins = (%q,%t,%v), want %q", got, found, err, "https://a.example")
	}
	// Removing every row stores an empty override, turning CORS off despite ENV.
	postSettings(t, h, url.Values{})
	got, found, err = h.Store.GetSetting("cors_origins")
	if err != nil || !found || got != "" {
		t.Fatalf("cors_origins = (%q,%t,%v), want empty override", got, found, err)
	}
}

func TestSaveSettingsReset(t *testing.T) {
	t.Parallel()
	h := newSettingsHandler(t)
	if err := h.Store.SetSetting("smtp_host", "dbhost"); err != nil {
		t.Fatal(err)
	}
	postSettings(t, h, url.Values{"smtp_host": {"ignored"}, "reset_smtp_host": {"1"}})
	if _, found, _ := h.Store.GetSetting("smtp_host"); found {
		t.Error("reset did not delete the DB override")
	}
}

func TestSettingsPageShowsEffectiveValues(t *testing.T) {
	t.Parallel()
	h := newSettingsHandler(t)
	// DB wins for host; env fills port.
	if err := h.Store.SetSetting("smtp_host", "dbhost"); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/admin/settings", nil)
	rec := httptest.NewRecorder()
	h.SettingsPage(rec, req)
	body := rec.Body.String()
	if !strings.Contains(body, "dbhost") {
		t.Error("DB override not rendered")
	}
	// The env allowlist is rendered as individual rows, not a comma blob, and
	// no source labels leak into the form.
	if !strings.Contains(body, `value="https://env.example"`) {
		t.Error("env origin not rendered as its own row")
	}
	if strings.Contains(body, "(database)") || strings.Contains(body, "(environment)") {
		t.Error("source labels should not be shown on fields")
	}
}
